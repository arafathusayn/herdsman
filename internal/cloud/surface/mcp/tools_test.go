package mcp

import (
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func TestARowCountIsExact(t *testing.T) {
	nothing := strings.Repeat("0", 1000)
	for text, want := range map[string]int{
		"1": 1, "10": 10, "500": 500, "499": 499, "1.0": 1, "1.000": 1, "500.0": 500, "5e2": 500, "5E+02": 500, "5E+1": 50, "0.5e2": 50, "0.01e2": 1, "5000e-1": 500,
		"12.5e1": 125, "100e0": 100, "1e-0": 1, "0.000000000000000000005e23": 500, "0." + nothing + "5e1003": 500, "5" + nothing + "e-1000": 5, "7e" + nothing + "1": 70,

		"0": 0, "-0": 0, "0.0": 0, "0e5": 0, "-1": 0, "-5e1": 0, "501": 0, "1000": 0, "1.5": 0, "0.5": 0, "1e3": 0, "5.01e2": 0, "12.5": 0, "5001e-1": 0,
		"0.99999999999999999": 0, "1.0000000000000001": 0, "500.00000000000001": 0, "500.99999999999999": 0, "1." + nothing + "1": 0,
		"1e999": 0, "1e-999": 0, "1e999999999999999999999": 0, "1e-999999999999999999999": 0, "0e999999999999999999999": 0, "1e18446744073709551616": 0, "1e-18446744073709551616": 0,
		"5" + nothing: 0, "0." + nothing + "5e1004": 0, `"10"`: 0, "null": 0, "true": 0, "false": 0, "[1]": 0, "{}": 0,
	} {
		if !json.Valid([]byte(text)) {
			t.Fatalf("%.40s is no JSON, so this shows nothing", text)
		}
		if got, ok := rowCount(text); ok != (want != 0) || ok && got != want {
			t.Errorf("%.40s: %d %v, want %d", text, got, ok, want)
		}
	}
}

// The library for fractions says the same about many numbers near the bounds.
func TestARowCountIsWhatTheFractionIs(t *testing.T) {
	r, good := rand.New(rand.NewPCG(1, 2)), 0
	for range 50_000 {
		text := fmt.Sprint(r.IntN(12))
		if n := r.IntN(4); n > 0 {
			text += "." + fmt.Sprintf("%0*d", n, r.IntN(12))
		}
		if r.IntN(3) > 0 {
			text += fmt.Sprintf("e%d", r.IntN(9)-4)
		}
		exact, ok := new(big.Rat).SetString(text)
		if !ok {
			t.Fatal(text)
		}
		want := exact.IsInt() && exact.Sign() > 0 && exact.Cmp(big.NewRat(mostRows, 1)) <= 0
		got, ok := rowCount(text)
		if ok != want || ok && exact.Cmp(big.NewRat(int64(got), 1)) != 0 {
			t.Fatalf("%s: %d %v", text, got, ok)
		}
		if ok {
			good++
		}
	}
	if good < 1000 {
		t.Error("only", good, "of them are good, so this shows little")
	}
}

func TestALongNumberCostsLittle(t *testing.T) {
	long := strings.Repeat("9", 4<<20)
	begin := time.Now()
	for _, text := range []string{long, "1." + long, "1e" + long, "1e-" + long, "0." + long + "e" + long} {
		if n, ok := rowCount(text); ok {
			t.Error(n)
		}
	}
	if took := time.Since(begin); took > 5*time.Second {
		t.Error("it took", took)
	}
}
