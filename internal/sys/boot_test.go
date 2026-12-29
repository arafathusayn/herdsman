package sys

import "testing"

func TestTheBootHasOneName(t *testing.T) {
	first, err := BootName()
	if err != nil || first == "" {
		t.Fatal(first, err)
	}
	if again, err := BootName(); err != nil || again != first {
		t.Errorf("%q, then %q (%v)", first, again, err)
	}
}

func TestOnlyAUUIDNamesABoot(t *testing.T) {
	const good = "a831e561-6715-445d-b0b1-c3771a79e9d8"
	for _, raw := range []string{good, good + "\n", "A831E561-6715-445D-B0B1-C3771A79E9D8"} {
		if got, err := parseBootName(raw); err != nil || got != good {
			t.Errorf("%q: %q %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "\n", "00000000-0000-0000-0000-000000000000", good[1:], good + "0", "x831e561-6715-445d-b0b1-c3771a79e9d8", "------------------------------------"} {
		if got, err := parseBootName(raw); err == nil || got != "" {
			t.Errorf("%q: %q", raw, got)
		}
	}
}
