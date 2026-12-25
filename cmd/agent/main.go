package main

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"time"

	"github.com/Gilfoyle3301/gometrics/internal/agent"
	models "github.com/Gilfoyle3301/gometrics/internal/model"
	"github.com/Gilfoyle3301/gometrics/internal/shared"
	"github.com/caarlos0/env/v11"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

type Agent struct {
	storage    models.Storage
	server     string
	key        string
	rateLimit  int
	realIP     string
	grpcRealIP string
	publicKey  *rsa.PublicKey
	grpcConn   *grpc.ClientConn
}

func NewAgent(serverURL, key string, rateLimit int) *Agent {
	realIP := localIP(serverURL)
	if realIP == "" {
		slog.Warn("could not determine local IP, X-Real-IP header will not be sent", "server", serverURL)
	}
	return &Agent{
		server:    serverURL,
		key:       key,
		rateLimit: rateLimit,
		realIP:    realIP,
		storage:   models.NewMemStorage(),
	}
}

var dialUDP = func(addr string) (net.Conn, error) {
	conn, err := net.Dial("udp4", addr)
	if err != nil {
		return net.Dial("udp", addr)
	}
	return conn, nil
}

func localIP(serverURL string) string {
	return localIPForAddr(dialAddr(serverURL))
}

func dialAddr(serverURL string) string {
	u, err := url.Parse(serverURL)
	if err != nil || u.Hostname() == "" {
		return ""
	}

	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}

	return net.JoinHostPort(u.Hostname(), port)
}

func localIPForAddr(addr string) string {
	if addr == "" {
		return ""
	}

	conn, err := dialUDP(addr)
	if err != nil {
		return ""
	}
	defer conn.Close()

	return conn.LocalAddr().(*net.UDPAddr).IP.String()
}

// WithPublicKey подключает публичный RSA-ключ: тела запросов к серверу
// шифруются, а подпись HashSHA256 считается от шифртекста.
func (a *Agent) WithPublicKey(pub *rsa.PublicKey) *Agent {
	a.publicKey = pub
	return a
}

func (a *Agent) WithGRPCConn(conn *grpc.ClientConn) *Agent {
	a.grpcConn = conn
	a.grpcRealIP = localIPForAddr(grpcTarget(conn.Target()))
	if a.grpcRealIP == "" {
		slog.Warn("could not determine local IP for grpc, x-real-ip metadata will not be sent", "target", conn.Target())
	}
	return a
}

func (a *Agent) updateGauge(name string, value float64) {
	_ = a.storage.Update(context.Background(), &models.Metrics{
		ID:    name,
		MType: models.Gauge,
		Value: &value,
	})
}

func (a *Agent) updateCounter(name string, delta int64) {
	_ = a.storage.Update(context.Background(), &models.Metrics{
		ID:    name,
		MType: models.Counter,
		Delta: &delta,
	})
}

func (a *Agent) collectRuntimeMetrics() {
	m := new(runtime.MemStats)
	runtime.ReadMemStats(m)

	gauges := map[string]float64{
		"Alloc":         float64(m.Alloc),
		"BuckHashSys":   float64(m.BuckHashSys),
		"Frees":         float64(m.Frees),
		"GCCPUFraction": m.GCCPUFraction,
		"GCSys":         float64(m.GCSys),
		"HeapAlloc":     float64(m.HeapAlloc),
		"HeapIdle":      float64(m.HeapIdle),
		"HeapInuse":     float64(m.HeapInuse),
		"HeapObjects":   float64(m.HeapObjects),
		"HeapReleased":  float64(m.HeapReleased),
		"HeapSys":       float64(m.HeapSys),
		"LastGC":        float64(m.LastGC),
		"Lookups":       float64(m.Lookups),
		"MCacheInuse":   float64(m.MCacheInuse),
		"MCacheSys":     float64(m.MCacheSys),
		"MSpanInuse":    float64(m.MSpanInuse),
		"MSpanSys":      float64(m.MSpanSys),
		"Mallocs":       float64(m.Mallocs),
		"NextGC":        float64(m.NextGC),
		"NumForcedGC":   float64(m.NumForcedGC),
		"OtherSys":      float64(m.OtherSys),
		"PauseTotalNs":  float64(m.PauseTotalNs),
		"StackInuse":    float64(m.StackInuse),
		"StackSys":      float64(m.StackSys),
		"Sys":           float64(m.Sys),
		"TotalAlloc":    float64(m.TotalAlloc),
		"NumGC":         float64(m.NumGC),
		"RandomValue":   rand.Float64(),
	}

	for name, value := range gauges {
		a.updateGauge(name, value)
	}

	a.updateCounter("PollCount", 1)

	slog.Info("Collect runtime metrics done")
}

func (a *Agent) collectSystemMetrics() {
	vm, err := mem.VirtualMemory()
	if err != nil {
		slog.Error("failed to read virtual memory", "error", err)
	} else {
		a.updateGauge("TotalMemory", float64(vm.Total))
		a.updateGauge("FreeMemory", float64(vm.Free))
	}

	utilizations, err := cpu.Percent(0, true)
	if err != nil {
		slog.Error("failed to read cpu utilization", "error", err)
		return
	}

	for i, u := range utilizations {
		a.updateGauge(fmt.Sprintf("CPUutilization%d", i+1), u)
	}
}

func (a *Agent) sendBatchHTTP(ctx context.Context, client *http.Client, metrics []models.Metrics) {
	body, err := json.Marshal(metrics)
	if err != nil {
		slog.Error("failed to marshal metrics", "error", err)
		return
	}

	payload := body
	if a.publicKey != nil {
		payload, err = shared.EncryptRSA(a.publicKey, body)
		if err != nil {
			slog.Error("failed to encrypt metrics", "error", err)
			return
		}
	}

	updateURL, err := url.JoinPath(a.server, "updates/")
	if err != nil {
		slog.Error("failed to build url", "error", err)
		return
	}

	var resp *http.Response
	err = shared.DoWithRetries(ctx, shared.RetryDelays,
		func(err error) bool { return err != nil },
		func(ctx context.Context) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, updateURL, bytes.NewReader(payload))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			if a.realIP != "" {
				req.Header.Set(shared.RealIPHeader, a.realIP)
			}
			if a.key != "" {
				req.Header.Set(shared.HashHeader, shared.CalcHash(payload, a.key))
			}

			r, err := client.Do(req)
			if err != nil {
				return err
			}

			_, _ = io.Copy(io.Discard, r.Body)
			r.Body.Close()

			resp = r
			return nil
		})
	if err != nil {
		slog.Error("failed to send metrics after retries", "error", err)
		return
	}

	if resp.StatusCode >= http.StatusBadRequest {
		slog.Error("server returned bad status", "status", resp.Status)
		return
	}

	a.resetCounters(metrics)
}

func (a *Agent) resetCounters(metrics []models.Metrics) {
	for _, m := range metrics {
		if m.MType == models.Counter && m.Delta != nil {
			a.updateCounter(m.ID, -*m.Delta)
		}
	}
}

func (a *Agent) reportMetrics(ctx context.Context, client *http.Client) {
	metrics, err := a.storage.GetAll(ctx)
	if err != nil {
		slog.Error("failed to get all metrics", "error", err)
		return
	}

	if len(metrics) == 0 {
		return
	}

	if a.grpcConn != nil {
		err := a.sendBatchGRPC(ctx, metrics)
		if err == nil {
			return
		}
		if status.Code(err) != codes.Unavailable {
			slog.Error("grpc update failed", "error", err)
			return
		}
		slog.Warn("grpc server unavailable, falling back to http", "error", err)
	}

	a.sendBatchHTTP(ctx, client, metrics)
}

var (
	address        *string
	reportInterval *int
	pollInterval   *int
	keyFlag        *string
	rateLimit      *int
	cryptoKey      *string
	grpcAddress    *string
	grpcTLSCA      *string
	configFile     *string
)

var (
	buildVersion string
	buildDate    string
	buildCommit  string
)

func init() {
	address = flag.String("a", "http://localhost:8080", "server address")
	reportInterval = flag.Int("r", 10, "report interval in seconds")
	pollInterval = flag.Int("p", 2, "poll interval in seconds")
	keyFlag = flag.String("k", "", "secret key for data signing")
	rateLimit = flag.Int("l", 1, "max number of concurrent requests to the server")
	cryptoKey = flag.String("crypto-key", "", "path to RSA public key PEM for encrypting requests")
	grpcAddress = flag.String("grpc-a", "", "gRPC server address (default: host and port of -a)")
	grpcTLSCA = flag.String("grpc-tls-ca", "", "path to CA certificate PEM for verifying the gRPC server")
	configFile = flag.String("c", "", "path to JSON configuration file")
	flag.StringVar(configFile, "config", "", "path to JSON configuration file (alias of -c)")
	flag.StringVar(grpcAddress, "grpc-address", "", "gRPC server address (alias of -grpc-a)")
}

func main() {
	run()
}

func run() {
	fmt.Print(shared.FormatBuildInfo(buildVersion, buildDate, buildCommit))

	flag.Parse()

	cfg := agent.NewConfig()
	if err := env.Parse(cfg); err != nil {
		slog.Error("failed to parse config", "error", err)
		os.Exit(1)
	}

	explicit := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) {
		explicit[f.Name] = true
	})

	configPath := shared.Resolve(explicit["c"] || explicit["config"], *configFile, cfg.Config, nil)
	fileCfg, err := agent.LoadFileConfig(configPath)
	if err != nil {
		slog.Error("failed to load config file", "error", err)
		os.Exit(1)
	}

	filePollInterval, err := shared.IntervalPtrSeconds(fileCfg.PollInterval)
	if err != nil {
		slog.Error("invalid poll_interval in config file", "error", err)
		os.Exit(1)
	}

	fileReportInterval, err := shared.IntervalPtrSeconds(fileCfg.ReportInterval)
	if err != nil {
		slog.Error("invalid report_interval in config file", "error", err)
		os.Exit(1)
	}

	addr := agent.NormalizeAddress(shared.Resolve(explicit["a"], *address, cfg.Address, fileCfg.Address))
	key := shared.Resolve(explicit["k"], *keyFlag, cfg.Key, fileCfg.Key)
	pIntervalSec := shared.Resolve(explicit["p"], *pollInterval, cfg.PollInterval, filePollInterval)
	rIntervalSec := shared.Resolve(explicit["r"], *reportInterval, cfg.ReportInterval, fileReportInterval)
	limit := shared.Resolve(explicit["l"], *rateLimit, cfg.RateLimit, fileCfg.RateLimit)
	cryptoKeyPath := shared.Resolve(explicit["crypto-key"], *cryptoKey, cfg.CryptoKey, fileCfg.CryptoKey)
	grpcAddr := shared.Resolve(explicit["grpc-a"] || explicit["grpc-address"], *grpcAddress, cfg.GRPCAddress, fileCfg.GRPCAddress)
	grpcTLSCAPath := shared.Resolve(explicit["grpc-tls-ca"], *grpcTLSCA, cfg.GRPCTLSCA, fileCfg.GRPCTLSCA)

	if pIntervalSec <= 0 || rIntervalSec <= 0 {
		slog.Error("intervals must be positive")
		os.Exit(1)
	}

	if limit <= 0 {
		slog.Error("rate limit must be positive")
		os.Exit(1)
	}

	pInterval := time.Duration(pIntervalSec) * time.Second
	rInterval := time.Duration(rIntervalSec) * time.Second

	var pubKey *rsa.PublicKey
	if cryptoKeyPath != "" {
		pubKey, err = shared.LoadPublicKey(cryptoKeyPath)
		if err != nil {
			slog.Error("failed to load crypto key", "error", err)
			os.Exit(1)
		}
	}

	grpcTargetAddr := grpcAddr
	if grpcTargetAddr == "" {
		grpcTargetAddr = addr
	}
	transportCreds := insecure.NewCredentials()
	if grpcTLSCAPath != "" {
		transportCreds, err = credentials.NewClientTLSFromFile(grpcTLSCAPath, "")
		if err != nil {
			slog.Error("failed to load grpc tls ca", "error", err)
			os.Exit(1)
		}
	}
	grpcConn, err := grpc.NewClient(grpcTarget(grpcTargetAddr), grpc.WithTransportCredentials(transportCreds))
	if err != nil {
		slog.Error("failed to create grpc client", "error", err)
		os.Exit(1)
	}
	defer grpcConn.Close()

	a := NewAgent(addr, key, limit).WithPublicKey(pubKey).WithGRPCConn(grpcConn)

	client := &http.Client{
		Timeout: 10 * time.Second,
	}

	ctx := context.Background()

	collectTicker := time.NewTicker(pInterval)
	defer collectTicker.Stop()

	systemTicker := time.NewTicker(pInterval)
	defer systemTicker.Stop()

	sendTicker := time.NewTicker(rInterval)
	defer sendTicker.Stop()

	go func() {
		for range collectTicker.C {
			a.collectRuntimeMetrics()
		}
	}()

	go func() {
		for range systemTicker.C {
			a.collectSystemMetrics()
		}
	}()

	go func() {
		for range sendTicker.C {
			a.reportMetrics(ctx, client)
		}
	}()

	select {}
}
