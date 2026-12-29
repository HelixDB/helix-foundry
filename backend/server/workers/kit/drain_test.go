package kit

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestDrain(t *testing.T) {
	t.Run("claims until the slots are full, and frees each as its job ends", func(t *testing.T) {
		slots := make(chan struct{}, 2)
		var running sync.WaitGroup
		var claims, ran atomic.Int32
		release := make(chan struct{})
		next := func(context.Context) (func(context.Context), error) {
			claims.Add(1)
			return func(context.Context) { <-release; ran.Add(1) }, nil
		}
		if !Drain(context.Background(), slots, &running, "claim failed", next) {
			t.Fatal("a drain that claimed reports none")
		}
		if claims.Load() != 2 || len(slots) != 2 {
			t.Fatalf("claimed %d jobs holding %d slots, want 2 and 2", claims.Load(), len(slots))
		}
		// Full: another drain claims nothing.
		if Drain(context.Background(), slots, &running, "claim failed", next) || claims.Load() != 2 {
			t.Fatal("a drain claimed with every slot taken")
		}
		close(release)
		running.Wait()
		if ran.Load() != 2 || len(slots) != 0 {
			t.Fatalf("%d jobs ran leaving %d slots held, want 2 and 0", ran.Load(), len(slots))
		}
	})

	t.Run("nothing due gives the slot back", func(t *testing.T) {
		slots := make(chan struct{}, 1)
		var running sync.WaitGroup
		claimed := Drain(context.Background(), slots, &running, "claim failed", func(context.Context) (func(context.Context), error) {
			return nil, nil
		})
		if claimed || len(slots) != 0 {
			t.Fatalf("claimed %v with %d slots held, want none", claimed, len(slots))
		}
	})

	t.Run("a failed claim gives the slot back and ends the drain", func(t *testing.T) {
		slots := make(chan struct{}, 3)
		var running sync.WaitGroup
		var claims atomic.Int32
		claimed := Drain(context.Background(), slots, &running, "claim failed", func(context.Context) (func(context.Context), error) {
			claims.Add(1)
			return nil, errors.New("database away")
		})
		if claimed || claims.Load() != 1 || len(slots) != 0 {
			t.Fatalf("claimed %v after %d tries with %d slots held, want one try and none held", claimed, claims.Load(), len(slots))
		}
	})

	t.Run("a stopped worker claims nothing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		slots := make(chan struct{}, 1)
		var running sync.WaitGroup
		if Drain(ctx, slots, &running, "claim failed", func(context.Context) (func(context.Context), error) {
			t.Fatal("claimed after the worker stopped")
			return nil, nil
		}) {
			t.Fatal("a stopped drain reports a claim")
		}
	})
}
