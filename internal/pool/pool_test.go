package pool

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type buffer struct {
	data []byte
	n    int
}

func (b *buffer) Reset() {
	b.data = b.data[:0]
	b.n = 0
}

func TestGetCreatesObjectViaFactory(t *testing.T) {
	created := 0
	p := New(func() *buffer {
		created++
		return &buffer{data: make([]byte, 0, 16)}
	})

	b := p.Get()

	require.NotNil(t, b)
	assert.Equal(t, 1, created)
	assert.Equal(t, 16, cap(b.data))
	assert.Zero(t, len(b.data))
}

func TestPutResetsStateAndObjectIsReused(t *testing.T) {
	p := New(func() *buffer {
		return &buffer{data: make([]byte, 0, 16)}
	})

	seen := make(map[*buffer]bool)
	reused := false
	for range 100 {
		b := p.Get()
		if seen[b] {
			reused = true
			assert.Zero(t, len(b.data), "Put must reset the state before storing")
			assert.Zero(t, b.n)
			assert.Equal(t, 16, cap(b.data), "capacity must be preserved")
		}
		seen[b] = true
		b.data = append(b.data, "hello"...)
		b.n = 42
		p.Put(b)
	}
	assert.True(t, reused, "object must be reused, not recreated")
}

func TestConcurrentGetPut(t *testing.T) {
	p := New(func() *buffer {
		return &buffer{data: make([]byte, 0, 8)}
	})

	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()

			b := p.Get()
			b.data = append(b.data, 'x')
			b.n++
			p.Put(b)
		}()
	}
	wg.Wait()
}
