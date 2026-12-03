package backend

import (
	"bytes"
	"io"
	goruntime "runtime"
	"sync"

	"github.com/IgorCielniak/getod/internal/pkg"
)

// ForEach runs fn(0..n-1) concurrently and returns the error of the lowest
// index that failed.
func ForEach(n int, fn func(i int) error) error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = fn(i)
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// ParseChunked splits r into pieces of about chunk bytes, each ending just
// after an occurrence of sep (a record boundary), parses them on all CPUs
// and returns the results in input order.
func ParseChunked(r io.Reader, sep []byte, chunk int, parse func([]byte) ([]*pkg.Package, error)) ([]*pkg.Package, error) {
	type job struct {
		i    int
		data []byte
	}
	type result struct {
		pkgs []*pkg.Package
		err  error
	}
	workers := goruntime.NumCPU()
	jobs := make(chan job, workers)
	var mu sync.Mutex
	results := map[int]result{}
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				pkgs, err := parse(j.data)
				mu.Lock()
				results[j.i] = result{pkgs, err}
				mu.Unlock()
			}
		}()
	}
	var carry []byte
	n := 0
	var readErr error
	for readErr == nil {
		buf := make([]byte, len(carry), len(carry)+chunk)
		copy(buf, carry)
		m, err := io.ReadFull(r, buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+m]
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			readErr = io.EOF
		} else if err != nil {
			readErr = err
			break
		}
		cut := len(buf)
		if readErr == nil {
			k := bytes.LastIndex(buf, sep)
			if k < 0 {
				carry = buf // one huge record: read more before cutting
				chunk *= 2
				continue
			}
			cut = k + len(sep)
		}
		carry = append([]byte(nil), buf[cut:]...)
		jobs <- job{n, buf[:cut]}
		n++
	}
	close(jobs)
	wg.Wait()
	if readErr != io.EOF {
		return nil, readErr
	}
	total := 0
	for i := 0; i < n; i++ {
		if results[i].err != nil {
			return nil, results[i].err
		}
		total += len(results[i].pkgs)
	}
	out := make([]*pkg.Package, 0, total)
	for i := 0; i < n; i++ {
		out = append(out, results[i].pkgs...)
	}
	return out, nil
}
