package core

import (
	"context"
	"sync/atomic"
)

var serialFlareSolves atomic.Bool
var singleFlareSlot = make(chan struct{}, 1)

// Keep the shared semaphore stable even when configuration is re-initialized.
// Each release captures whether it acquired the additional serial gate.
// The context-aware form lets a canceled search/shutdown stop waiting for a
// browser slot instead of hanging up to a solve timeout.
func acquireFlareSlotContext(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	serial := serialFlareSolves.Load()
	acquiredSerial := false
	if serial {
		select {
		case singleFlareSlot <- struct{}{}:
			acquiredSerial = true
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	select {
	case flareSolveSem <- struct{}{}:
		return func() {
			<-flareSolveSem
			if acquiredSerial {
				<-singleFlareSlot
			}
		}, nil
	case <-ctx.Done():
		if acquiredSerial {
			<-singleFlareSlot
		}
		return nil, ctx.Err()
	}
}

func acquireFlareSlot() func() {
	release, err := acquireFlareSlotContext(context.Background())
	if err != nil {
		return func() {}
	}
	return release
}
