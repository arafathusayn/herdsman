package memory_test

import (
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

func TestContract(t *testing.T) {
	peopletest.Contract(t, func(testing.TB) func() people.Store {
		s := &memory.Store{}
		return func() people.Store { return s }
	})
}
