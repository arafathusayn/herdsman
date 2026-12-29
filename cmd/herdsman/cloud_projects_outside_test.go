package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Admins look after a project with the real commands, against the real server.
func TestAdminsLookAfterAProjectWithTheRealCommands(t *testing.T) {
	g := newPretendGoogle(t)
	program := g.program()
	t.Setenv("HERDSMAN_CLOUD_TEST", g.folder)
	key, _ := receiptKey(t)
	folder, listen := filepath.Join(t.TempDir(), "cloud"), freePort(t)
	address := "http://" + listen
	where := cloudOptions(folder, key)
	if out, err := exec.Command(program, append(append(append([]string{"cloud", "init"}, where...), cloudSettings...), "--url", address)...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	run := startCloud(t, program, append(where, "--listen", listen)...)
	defer func() {
		if t.Failed() {
			_ = run.Process.Kill()
			_ = run.Wait()
			t.Logf("the log:\n%s", run.log)
		}
	}()

	c := newAdminsComputer(t, g, program)
	c.signIn(address, "ada@example.org") // The first is the admin of the Cloud.
	bob := g.computer(address, "bob@example.org").enter().GetId()
	eve := g.computer(address, "eve@example.org").enter().GetId()

	c.run(0, []string{"The Cloud shows you no project."}, "projects")
	var made struct {
		OperationID string `json:"operation_id"`
		Project     struct{ ID, Name string }
	}
	if err := json.Unmarshal([]byte(c.run(0, nil, "projects", "create", "The API", "--json")), &made); err != nil || made.Project.Name != "The API" {
		t.Fatalf("%v %+v", err, made)
	}
	id := made.Project.ID
	c.run(0, []string{"recorded the new project The API (" + id + ")"}, "projects", "create", "The API", "--operation", made.OperationID)
	c.run(1, []string{"another project has this name"}, "projects", "create", "The API")
	c.run(1, []string{"at most 200 bytes"}, "projects", "create", " x")
	c.run(0, []string{"not in it"}, "projects")
	c.run(0, nil, "projects", "create", "Secret")

	in := []string{"--project", "The API"}
	at := func(args ...string) []string { return append(args, in...) }
	c.run(0, []string{"as a member"}, at("members", "add", "bob@example.org")...)
	c.run(1, []string{"in the project already"}, at("members", "add", bob)...)
	c.run(0, []string{"was made an admin of the project"}, at("members", "make-admin", "bob@example.org")...)
	c.run(1, []string{"an admin of the project already"}, at("members", "make-admin", "bob@example.org")...)
	c.run(1, []string{"Take that away first"}, at("members", "remove", "bob@example.org")...)

	// Bob looks after this project, and neither sees the other one nor eve.
	c.signIn(address, "bob@example.org")
	if out := c.run(0, []string{"The API  admin"}, "projects"); strings.Contains(out, "Secret") {
		t.Errorf("bob sees\n%s", out)
	}
	c.run(1, []string{"no project that you may see"}, "members", "--project", "Secret")
	c.run(1, []string{"nobody whom you may see", "by that"}, at("members", "add", "eve@example.org")...)
	c.run(0, []string{eve, "as a member"}, at("members", "add", eve)...)
	c.run(0, []string{"eve@example.org  member"}, at("members")...)
	c.run(1, []string{"or you may not do this"}, at("members", "make-admin", "eve@example.org")...)
	c.run(1, []string{"or you may not do this"}, "projects", "create", "Mine")
	c.run(0, []string{"git.example.org/team/web"}, at("repositories", "add", "https://me:PLANTED@git.example.org:8443/Team/Web.git")...)
	c.run(1, []string{"has this repository already"}, at("repositories", "add", "git@git.example.org:team/web")...)
	c.run(0, []string{"git.example.org/team/web  The API"}, "repositories")
	c.run(1, []string{"or you may not do this"}, "projects", "rename", "The API", "API")
	c.run(0, []string{"was taken out of the project The API"}, at("members", "remove", "eve@example.org", "--operation", "op_gone")...)
	c.run(0, []string{"was taken out of the project The API"}, at("members", "remove", "id:"+eve, "--operation", "op_gone")...)
	c.run(0, []string{"git.example.org/team/web", "was taken out of the project"}, at("repositories", "remove", "ssh://git@git.example.org/team/web")...)
	c.run(0, []string{"shows you no repository"}, at("repositories")...)

	g.pass(2 * time.Minute)
	c.signIn(address, "ada@example.org")
	c.run(0, []string{"recorded the order to rename the project The API", "came back: API"}, "projects", "rename", "The API", "API")
	in[1] = "API"
	c.run(0, []string{"was dismissed as an admin of the project API"}, at("members", "dismiss-admin", "bob@example.org")...)
	c.run(1, []string{"is not an admin of the project"}, at("members", "dismiss-admin", "bob@example.org")...)
	c.run(0, []string{"bob@example.org  member"}, at("members")...)
	_ = run.Process.Kill()
	_ = run.Wait() // Then nothing writes to the log.
	if strings.Contains(run.log.String(), "PLANTED") {
		t.Error("the password is in the server's log")
	}
}
