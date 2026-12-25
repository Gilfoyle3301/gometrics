package main

import (
	"context"
	"crypto/rsa"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Gilfoyle3301/gometrics/internal/audit"
	"github.com/Gilfoyle3301/gometrics/internal/config/server"
	"github.com/Gilfoyle3301/gometrics/internal/grpcserver"
	"github.com/Gilfoyle3301/gometrics/internal/handler"
	"github.com/Gilfoyle3301/gometrics/internal/middleware"
	models "github.com/Gilfoyle3301/gometrics/internal/model"
	pb "github.com/Gilfoyle3301/gometrics/internal/proto"
	"github.com/Gilfoyle3301/gometrics/internal/shared"
	"github.com/Gilfoyle3301/gometrics/migrations"
	"github.com/caarlos0/env/v11"
	"github.com/gorilla/mux"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/soheilhy/cmux"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

var (
	storeInterval   = flag.Int("i", 300, "time interval save to file in seconds")
	fileStoragePath = flag.String("s", "", "path save metrics")
	restore         = flag.Bool("r", false, "restore metrics from file")
	address         = flag.String("a", "localhost:8080", "server address")
	dataBaseDSN     = flag.String("d", "", "database DSN")
	keyFlag         = flag.String("k", "", "secret key for data signing")
	strictSignature = flag.Bool("strict-signature", false, "reject requests without a valid signature")
	auditFile       = flag.String("audit-file", "", "path to audit log file")
	auditURL        = flag.String("audit-url", "", "URL to send audit events")
	cryptoKey       = flag.String("crypto-key", "", "path to RSA private key PEM for decrypting request bodies")
	trustedSubnet   = flag.String("t", "", "trusted subnet CIDR for incoming metrics")
	grpcAddress     = flag.String("grpc-a", "", "gRPC server address (default: multiplexed with HTTP on -a)")
	grpcTLSCert     = flag.String("grpc-tls-cert", "", "path to TLS certificate PEM for the gRPC server")
	grpcTLSKey      = flag.String("grpc-tls-key", "", "path to TLS private key PEM for the gRPC server")
	configFile      = flag.String("c", "", "path to JSON configuration file")
)

var (
	buildVersion string
	buildDate    string
	buildCommit  string
)

// shutdownTimeout — сколько ждём завершения активных запросов после сигнала.
const shutdownTimeout = 5 * time.Second

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() (retErr error) {
	fmt.Print(shared.FormatBuildInfo(buildVersion, buildDate, buildCommit))

	flag.StringVar(configFile, "config", "", "path to JSON configuration file (alias of -c)")
	flag.StringVar(grpcAddress, "grpc-address", "", "gRPC server address (alias of -grpc-a)")
	flag.Parse()

	cfg := server.NewConfig()

	if err := env.Parse(cfg); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}

	explicit := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) {
		explicit[f.Name] = true
	})

	configPath := shared.Resolve(explicit["c"] || explicit["config"], *configFile, cfg.Config, nil)
	fileCfg, err := server.LoadFileConfig(configPath)
	if err != nil {
		return fmt.Errorf("load config file: %w", err)
	}

	fileStoreInterval, err := shared.IntervalPtrSeconds(fileCfg.StoreInterval)
	if err != nil {
		return fmt.Errorf("invalid store_interval in config file: %w", err)
	}

	addr := shared.Resolve(explicit["a"], *address, cfg.Address, fileCfg.Address)
	saveIntervalSec := shared.Resolve(explicit["i"], *storeInterval, cfg.StoreInterval, fileStoreInterval)
	storagePath := shared.Resolve(explicit["s"], *fileStoragePath, cfg.FileStoragePath, fileCfg.StoreFile)
	needRestore := shared.Resolve(explicit["r"], *restore, cfg.Restore, fileCfg.Restore)
	dataBaseDSN := shared.Resolve(explicit["d"], *dataBaseDSN, cfg.DatabaseDSN, fileCfg.DatabaseDSN)
	key := shared.Resolve(explicit["k"], *keyFlag, cfg.Key, fileCfg.Key)
	requireSignature := shared.Resolve(explicit["strict-signature"], *strictSignature, cfg.SignatureRequired, fileCfg.SignatureRequired)
	auditFilePath := shared.Resolve(explicit["audit-file"], *auditFile, cfg.AuditFile, fileCfg.AuditFile)
	auditURLValue := shared.Resolve(explicit["audit-url"], *auditURL, cfg.AuditURL, fileCfg.AuditURL)
	cryptoKeyPath := shared.Resolve(explicit["crypto-key"], *cryptoKey, cfg.CryptoKey, fileCfg.CryptoKey)
	trustedSubnetCIDR := shared.Resolve(explicit["t"], *trustedSubnet, cfg.TrustedSubnet, fileCfg.TrustedSubnet)
	grpcAddr := shared.Resolve(explicit["grpc-a"] || explicit["grpc-address"], *grpcAddress, cfg.GRPCAddress, fileCfg.GRPCAddress)
	grpcTLSCertPath := shared.Resolve(explicit["grpc-tls-cert"], *grpcTLSCert, cfg.GRPCTLSCert, fileCfg.GRPCTLSCert)
	grpcTLSKeyPath := shared.Resolve(explicit["grpc-tls-key"], *grpcTLSKey, cfg.GRPCTLSKey, fileCfg.GRPCTLSKey)

	ctx := context.Background()

	logger, err := zap.NewDevelopment()
	if err != nil {
		return fmt.Errorf("init logger: %w", err)
	}
	defer logger.Sync()
	sg := logger.Sugar()

	var privKey *rsa.PrivateKey
	if cryptoKeyPath != "" {
		privKey, err = shared.LoadPrivateKey(cryptoKeyPath)
		if err != nil {
			return fmt.Errorf("load crypto key: %w", err)
		}
	}

	var trustedNet *net.IPNet
	if trustedSubnetCIDR != "" {
		_, trustedNet, err = net.ParseCIDR(trustedSubnetCIDR)
		if err != nil {
			return fmt.Errorf("invalid trusted subnet: %w", err)
		}
	}

	if saveIntervalSec < 0 {
		return errors.New("store interval must not be negative")
	}

	saveInterval := time.Duration(saveIntervalSec) * time.Second

	r := mux.NewRouter()
	var storage models.Storage
	switch {
	case dataBaseDSN != "":
		dbpool, err := pgxpool.New(ctx, dataBaseDSN)
		if err != nil {
			return fmt.Errorf("connect to database: %w", err)
		}
		defer dbpool.Close()

		if err := applyMigrations(dataBaseDSN); err != nil {
			return fmt.Errorf("apply migrations: %w", err)
		}

		storage = models.NewDBStorage(dbpool)

		dbh := handler.NewDBHandler(dbpool, sg)
		r.Handle("/ping", middleware.LoggerMiddleware(http.HandlerFunc(dbh.Ping), sg)).Methods("GET")

	case storagePath != "":
		fileStore, err := models.NewFileStorage(models.NewMemStorage(), storagePath, needRestore)
		if err != nil {
			return fmt.Errorf("init file storage: %w", err)
		}

		fileStore.StartSync(saveInterval, func(err error) {
			sg.Errorw("failed to save metrics", "error", err)
		})

		storage = fileStore

	default:
		storage = models.NewMemStorage()
	}

	// финальный сброс: для файлового хранилища это последние метрики за интервал
	defer func() {
		if cerr := storage.Close(); cerr != nil {
			sg.Errorw("failed to close storage", "error", cerr)
			if retErr == nil {
				retErr = cerr
			}
		}
	}()

	var observers []audit.Observer
	if auditFilePath != "" {
		fileObserver, err := audit.NewFileObserver(auditFilePath)
		if err != nil {
			return fmt.Errorf("init audit file observer: %w", err)
		}
		observers = append(observers, fileObserver)
	}
	if auditURLValue != "" {
		observers = append(observers, audit.NewURLObserver(auditURLValue))
	}

	var notifier *audit.Notifier
	if len(observers) > 0 {
		notifier = audit.NewNotifier(sg, observers...)
		defer func() {
			if cerr := notifier.Close(); cerr != nil {
				sg.Errorw("failed to close audit notifier", "error", cerr)
			}
		}()
	}

	var opts []handler.Option
	if notifier != nil {
		opts = append(opts, handler.WithAudit(notifier))
	}
	handle := handler.New(storage, sg, opts...)

	updateParam := middleware.LoggerMiddleware(middleware.Decompress(http.HandlerFunc(handle.UpdateMetrics)), sg)
	updateJSON := middleware.LoggerMiddleware(middleware.Decompress(http.HandlerFunc(handle.UpdateMetric)), sg)
	updateBatch := middleware.LoggerMiddleware(middleware.Decompress(http.HandlerFunc(handle.UpdateMetricsBatch)), sg)
	getParam := middleware.LoggerMiddleware(middleware.Decompress(http.HandlerFunc(handle.GetMetrics)), sg)
	getJSON := middleware.LoggerMiddleware(middleware.Decompress(http.HandlerFunc(handle.GetMetric)), sg)

	r.Handle("/update/{type}/{name}/{value}", updateParam).Methods("POST")
	r.Handle("/update", updateJSON).Methods("POST")
	r.Handle("/update/", updateJSON).Methods("POST")
	r.Handle("/updates/", updateBatch).Methods("POST")
	r.Handle("/updates", updateBatch).Methods("POST")
	r.Handle("/value/{type}/{name}", getParam).Methods("GET")
	r.Handle("/value", getJSON).Methods("POST")
	r.Handle("/value/", getJSON).Methods("POST")

	r.Handle("/", middleware.LoggerMiddleware(http.HandlerFunc(handle.MainPage), sg)).Methods("GET")

	var root http.Handler = r
	root = middleware.DecryptMiddleware(root, privKey)
	root = middleware.RequestHashMiddleware(root, key, requireSignature)
	root = middleware.GunZipMiddleware(root)
	root = middleware.TrustedSubnetMiddleware(root, trustedNet)
	root = middleware.ResponseHashMiddleware(root, key)

	if (grpcTLSCertPath == "") != (grpcTLSKeyPath == "") {
		return errors.New("grpc-tls-cert and grpc-tls-key must be set together")
	}
	var grpcOpts []grpc.ServerOption
	if grpcTLSCertPath != "" {
		tlsCreds, err := credentials.NewServerTLSFromFile(grpcTLSCertPath, grpcTLSKeyPath)
		if err != nil {
			return fmt.Errorf("load grpc tls credentials: %w", err)
		}
		grpcOpts = append(grpcOpts, grpc.Creds(tlsCreds))
	}
	grpcOpts = append(grpcOpts, grpc.UnaryInterceptor(grpcserver.TrustedSubnetUnaryInterceptor(trustedNet)))
	grpcSrv := grpc.NewServer(grpcOpts...)
	var grpcNotifier grpcserver.AuditNotifier
	if notifier != nil {
		grpcNotifier = notifier
	}
	pb.RegisterMetricsServer(grpcSrv, grpcserver.New(storage, sg, grpcNotifier))

	httpLn, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}

	var rootLn net.Listener
	var grpcLn net.Listener
	var muxer cmux.CMux
	if grpcAddr != "" {
		grpcLn, err = net.Listen("tcp", grpcAddr)
		if err != nil {
			return fmt.Errorf("listen grpc %s: %w", grpcAddr, err)
		}
	} else {
		rootLn = httpLn
		muxer = cmux.New(rootLn)
		grpcLn = muxer.Match(cmux.HTTP2())
		httpLn = muxer.Match(cmux.Any())
	}

	srv := &http.Server{Handler: root}

	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	serveErr := make(chan error, 3)
	go func() {
		serveErr <- grpcSrv.Serve(grpcLn)
	}()
	go func() {
		serveErr <- srv.Serve(httpLn)
	}()
	if muxer != nil {
		go func() {
			serveErr <- muxer.Serve()
		}()
	}

	grpcLogAddr := grpcAddr
	if grpcLogAddr == "" {
		grpcLogAddr = addr
	}
	sg.Infow("server started", "address", addr, "grpc_address", grpcLogAddr)

	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("server failed: %w", err)
		}
	case <-signalCtx.Done():
		sg.Infow("shutdown signal received")
	}

	// возвращаем сигналам штатную обработку: повторный SIGTERM завершает процесс сразу
	stopSignals()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		sg.Errorw("graceful shutdown failed", "error", err)
	}

	stopped := make(chan struct{})
	go func() {
		grpcSrv.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-shutdownCtx.Done():
		grpcSrv.Stop()
	}

	if rootLn != nil {
		_ = rootLn.Close()
	}
	_ = grpcLn.Close()

	return nil
}

func applyMigrations(dsn string) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return fmt.Errorf("open database for migrations: %w", err)
	}
	defer db.Close()

	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("set goose dialect: %w", err)
	}

	if err := goose.Up(db, "."); err != nil {
		return fmt.Errorf("goose up: %w", err)
	}

	return nil
}
