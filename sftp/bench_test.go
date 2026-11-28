package sftp

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

// BenchmarkPutSmall stores many 64 KiB blobs from 16 goroutines, like a
// backup writing chunks, with 1, 4 (the default) and 8 SFTP sessions. It
// needs the test SFTP server (make test-services):
//
//	go test -run '^$' -bench PutSmall -benchtime 2000x ./sftp/
func BenchmarkPutSmall(b *testing.B) {
	for _, n := range []int{1, 4, 8} {
		b.Run(fmt.Sprintf("sessions=%d", n), func(b *testing.B) {
			cfg := testConfig(b)
			cfg.Sessions = n
			benchmarkPutSmall(b, newTestStore(b, cfg))
		})
	}
}

func benchmarkPutSmall(b *testing.B, s *Store) {
	const workers = 16
	data := make([]byte, 64<<10)
	rand.Read(data)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	var next atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := next.Add(1)
				if i > int64(b.N) {
					return
				}
				name := fmt.Sprintf("chunks/%02x/%d", i%256, i)
				if err := s.Put(b.Context(), name, bytes.NewReader(data), int64(len(data)), nil); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	b.StopTimer()
	close(errs)
	for err := range errs {
		b.Fatal(err)
	}
}
