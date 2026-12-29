package figures

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestOneListAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		line, got := newTurns(), make(chan string, 10)
		ask := func(ctx context.Context, person string) {
			go func() {
				back, err := line.take(ctx, person)
				if err != nil {
					got <- person + ": " + err.Error()
					return
				}
				got <- person
				time.Sleep(time.Second)
				back()
			}()
			synctest.Wait()
		}
		next := func(want string) {
			t.Helper()
			synctest.Wait()
			select {
			case one := <-got:
				if one != want {
					t.Errorf("%q comes, want %q", one, want)
				}
			default:
				t.Errorf("nobody comes, want %q", want)
			}
		}
		none := func() {
			t.Helper()
			synctest.Wait()
			if len(got) != 0 {
				t.Errorf("%q comes too early", <-got)
			}
		}
		leaves, leave := context.WithCancel(t.Context())
		ask(t.Context(), "ann")
		next("ann")
		ask(t.Context(), "ann") // One of hers is read, and one waits.
		ask(leaves, "eve")
		ask(t.Context(), "bob")
		none()
		ask(t.Context(), "ann")
		next("ann: " + ErrBusy.Error())
		leave()
		next("eve: " + context.Canceled.Error())
		time.Sleep(time.Second)
		next("ann")
		none()
		time.Sleep(time.Second)
		next("bob")
		time.Sleep(time.Second)
		ask(t.Context(), "eve") // Whoever left can ask again, and nobody has kept the turn.
		next("eve")
		time.Sleep(time.Second)
	})
}

func TestNobodyWaitsForeverForAList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		line := newTurns()
		back, err := line.take(t.Context(), "ann")
		if err != nil {
			t.Fatal(err)
		}
		for range 2 { // The second time shows that bob is not in the line any more.
			begun := time.Now()
			if _, err := line.take(t.Context(), "bob"); !errors.Is(err, ErrBusy) || time.Since(begun) != longestWait {
				t.Errorf("after %v: %v", time.Since(begun), err)
			}
		}
		back()
		if _, err := line.take(t.Context(), "bob"); err != nil {
			t.Error(err)
		}
	})
}
