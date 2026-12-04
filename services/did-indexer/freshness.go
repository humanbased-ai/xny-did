package main

import (
	"sync/atomic"
	"time"
)

const verificationLifetime = 30 * time.Second

type verifiedCheckpoint struct {
	number    uint64
	checkedAt time.Time
}

type indexFreshness struct {
	last atomic.Pointer[verifiedCheckpoint]
}

func (f *indexFreshness) update(number uint64, caughtUp bool) {
	if caughtUp {
		f.last.Store(&verifiedCheckpoint{number: number, checkedAt: time.Now()})
		return
	}
	f.last.Store(nil)
}

func (f *indexFreshness) synced(number uint64) bool {
	last := f.last.Load()
	return last != nil && last.number == number && time.Since(last.checkedAt) < verificationLifetime
}
