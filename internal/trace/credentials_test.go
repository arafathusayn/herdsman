package trace

import "testing"

func TestAnAtSignInAPasswordIsRedactedWithIt(t *testing.T) {
	got := redactArgs([]string{"fetch", "https://user:pa@ss-word@host.example/team/repo@v1", "ssh://git@host.example/x"})
	if want := "fetch https://host.example/team/repo@v1 ssh://host.example/x"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
