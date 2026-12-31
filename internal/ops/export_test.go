package ops

import "github.com/arafathusayn/herdsman/internal/daemon/store"

// MarkIntendedForTest leaves a step as a crash after its intent would.
func (e *Engine) MarkIntendedForTest(id string, ordinal int) error {
	return e.setStep(id, ordinal, StepPending, StepIntended, "")
}

// OutlastForTest is the context that the probe of a failed step gets.
var OutlastForTest = outlast

// EngineConnForTest shares an engine's connection with a second engine.
func EngineConnForTest(e *Engine) store.Conn { return e.db }

// FinishOneForTest drops the mark of one undo.
var FinishOneForTest = finishOne
