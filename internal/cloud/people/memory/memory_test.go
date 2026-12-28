package memory_test

import (
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

func TestContract(t *testing.T) {
	peopletest.Contract(t, func(testing.TB) func() peopletest.Fixture {
		s := memory.New()
		return func() peopletest.Fixture { return peopletest.OnMemory(s) }
	})
}
