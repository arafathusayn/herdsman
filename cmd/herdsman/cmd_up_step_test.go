package main

import (
	"testing"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// A step number that the request cannot carry is refused, not turned into another step.
func TestStepFlagRefusesANumberThatDoesNotFit(t *testing.T) {
	var got []*daemonv1.StepVerdict
	f := stepFlag{&got}
	for _, v := range []string{"4294967297=done", "2147483648=rerun", "-2147483649=done", "x=done", "1=other", "1"} {
		if err := f.Set(v); err == nil {
			t.Errorf("%s was taken as step %d", v, got[len(got)-1].GetStep())
		}
	}
	if err := f.Set("3=rerun"); err != nil || len(got) != 1 || got[0].GetStep() != 3 || got[0].GetVerdict() != "rerun" {
		t.Errorf("3=rerun: %v, %v", got, err)
	}
}
