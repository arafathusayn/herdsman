package sys

import (
	"context"
	"os"
	"os/signal"
	"slices"
)

// Notify is signal.Notify without the signals that this program was started
// with ignored, as nohup does it: asking for one would switch it on again.
func Notify(c chan<- os.Signal, signals ...os.Signal) {
	if signals = heeded(signals); len(signals) > 0 { // signal.Notify takes none for all
		signal.Notify(c, signals...)
	}
}

// NotifyContext is a context that ends on one of signals, without those that
// Notify leaves out.
func NotifyContext(signals ...os.Signal) (context.Context, context.CancelFunc) {
	if signals = heeded(signals); len(signals) > 0 {
		return signal.NotifyContext(context.Background(), signals...)
	}
	return context.WithCancel(context.Background())
}

func heeded(signals []os.Signal) []os.Signal {
	return slices.DeleteFunc(slices.Clone(signals), signal.Ignored)
}
