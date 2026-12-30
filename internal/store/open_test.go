package store

import (
	"errors"
	"sync"
	"testing"
)

// openTogether opens the same data several times at the same moment, as `serve` and `kill` may.
func openTogether(home string) error {
	var wg sync.WaitGroup
	start, errs := make(chan struct{}), make([]error, 8)
	for i := range errs {
		wg.Go(func() {
			<-start
			s, err := Open(home)
			if errs[i] = err; err == nil {
				s.Close()
			}
		})
	}
	close(start)
	wg.Wait()
	return errors.Join(errs...)
}

func TestDataCanBeOpenedByManyAtOnce(t *testing.T) {
	for range 40 {
		home := t.TempDir()
		if err := openTogether(home); err != nil {
			t.Fatal("new data: ", err)
		}
		if err := openTogether(home); err != nil {
			t.Fatal("data that was there: ", err)
		}
	}
}
