package transport

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/vault"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/keyfile"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/vaulttest"
	"github.com/arafathusayn/herdsman/internal/cloud/webhook"
)

const canaryHook = "canary-hook-9c1e"

var canaryMaster = []byte("canary-master-key-of-32-bytes-ok")

// This test runs itself as another program with every log of the Go library switched on.
// That program uses the keys in all the ways there are, prints everything that it gets,
// and writes down what a store would have on the disk. No key may be in any of it.
func TestNoKeyIsInAnyOutputLogOrFile(t *testing.T) {
	if dir := os.Getenv("HERDSMAN_TEST_CANARY"); dir != "" {
		useEverything(t, dir)
		return
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "outside", "master")
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte(base64.StdEncoding.EncodeToString(canaryMaster)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), "HERDSMAN_TEST_CANARY="+dir, "GODEBUG=http2debug=2,netdns=2")
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("everything was used")) {
		t.Fatalf("%v\n%s", err, out)
	}
	texts := map[string][]byte{"the output": out}
	err = filepath.WalkDir(filepath.Join(dir, "data"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			texts[d.Name()], err = os.ReadFile(path)
		}
		return err
	})
	if err != nil || len(texts) != 2 {
		t.Fatalf("%d texts, %v", len(texts), err)
	}
	for where, text := range texts {
		for _, key := range [][]byte{[]byte(canary), []byte(canaryHook), canaryMaster} {
			for _, form := range forms(key) {
				if bytes.Contains(text, []byte(form)) {
					t.Errorf("a key is in %s as %q", where, form)
				}
			}
		}
	}
}

// forms are the ways in which a key could be written.
func forms(key []byte) []string {
	all := []string{string(key), hex.EncodeToString(key), strings.ToUpper(hex.EncodeToString(key)), strings.Trim(fmt.Sprint(key), "[]"), fmt.Sprintf("%#v", key)}
	// Base64 of a text differs with its place in a longer one. The ends depend on what
	// stands beside it, so they are cut off.
	for before := range 3 {
		text := base64.StdEncoding.EncodeToString(append(make([]byte, before), key...))
		all = append(all, text[4:len(text)-4])
	}
	return all
}

func useEverything(t *testing.T, dir string) {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug})))
	show := func(values ...any) {
		for _, v := range values {
			fmt.Printf("%v %+v %#v %s %x\n", v, v, v, v, v)
			slog.Info("shown", "value", v)
			log.Print(v)
			text, err := json.Marshal(v)
			fmt.Println(string(text), err)
		}
	}
	master, err := keyfile.Read(filepath.Join(dir, "outside", "master"), filepath.Join(dir, "data"))
	show(master, err)
	store := new(memory.Store)
	v, err := vault.New(t.Context(), store, "installation", vaulttest.Master(t, 9))
	show(v, err)
	api, hook := vaulttest.Place(1, vault.API), vaulttest.Place(1, vault.Webhook)
	show(v.Put(t.Context(), api, []byte(canary)), v.Put(t.Context(), api, []byte(canary)), v.Put(t.Context(), api, []byte(canary+"\n")), v.Put(t.Context(), hook, []byte(canaryHook)))
	v, err = vault.New(t.Context(), store, "installation", master, vaulttest.Master(t, 9))
	show(v, err)
	for _, p := range []vault.Place{api, hook, vaulttest.Place(2, vault.API)} {
		key, err := v.Open(t.Context(), p)
		show(key, &key, struct{ key any }{key}, err)
	}

	status := 200
	var arrived atomic.Int32
	w := start(t, example(), func(rw http.ResponseWriter, r *http.Request) {
		arrived.Add(1)
		if !strings.Contains(r.Header.Get("Authorization"), canary) {
			t.Error("the tool got no key, so this test shows nothing")
		}
		rw.WriteHeader(status)
		if status == 201 {
			_ = r.Header.Write(rw) // A tool that repeats what it got.
		}
	})
	w.transport.keys = v
	for _, status = range []int{200, 201, 302, 401, 429, 500} {
		for connection, operation := range []string{"task.read", "task.update"} {
			p := api
			p.Connection = fmt.Sprint("connection_", status, "_", connection)
			if err := v.Put(t.Context(), p, []byte(canary)); err != nil {
				t.Fatal(err)
			}
			turn, err := w.transport.Reserve(t.Context(), p, p.Connection, operation)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := turn.Send(t.Context(), id)
			show(turn, answer, string(answer.Body), err)
			// A connection that failed would show no key either, and prove nothing.
			want := map[int]string{200: "<nil>", 201: "repeats the key", 302: "sent us elsewhere", 401: "<nil>", 429: "too many", 500: "has trouble"}[status]
			if !strings.Contains(fmt.Sprint(err), want) || err == nil && answer.Status != status {
				t.Errorf("status %d, %s: %+v %v", status, operation, answer, err)
			}
		}
	}
	if n := arrived.Load(); n != 12 {
		t.Errorf("%d requests reached the tool, want 12", n)
	}
	w.server.Close()
	turn, err := w.transport.Reserve(t.Context(), api, "payer", "task.read")
	show(err)
	_, err = turn.Send(t.Context(), id)
	// Not the clients: their own work goes on while this prints.
	show(err, w.transport.keys, w.transport.tools, w.transport.budgets)

	checker := webhook.New(v)
	code := hmac.New(sha256.New, []byte(canaryHook))
	io.WriteString(code, "body")
	for _, signature := range []string{hex.EncodeToString(code.Sum(nil)), "00"} {
		report, err := checker.Check(context.Background(), hook, webhook.Rule{Header: "S"}, http.Header{"S": {signature}}, strings.NewReader("body"))
		show(checker, report, err)
	}
	err = store.Write(t.Context(), func(tx vault.Tx) error {
		name, err := tx.Master()
		if err != nil {
			return err
		}
		all, err := tx.All()
		if err != nil {
			return err
		}
		show(all)
		raw := []byte(name)
		for _, k := range all {
			raw = append(append(raw, fmt.Sprint(k.Place)...), k.Box...)
		}
		return os.WriteFile(filepath.Join(dir, "data", "store"), raw, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("everything was used")
}
