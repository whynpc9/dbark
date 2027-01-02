package testkit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Agent is a scripted stand-in for a coding agent. It works like a real one:
// it reads the context that the CLI prints, writes files into its workspace
// and runs dbark as a separate process. It makes no decisions of its own, so
// a test run is repeatable. Env should hold the sandbox credential only.
type Agent struct {
	Binary Binary
	Dir    string // working directory, with the configuration in it
	Prog   string // prog directory below Dir
	Config string // configuration file for commands that use the sandbox
	Env    []string
	Claim  string // token of the object that this agent holds, if any
	// Check sees all output, for example to search it for secrets.
	Check func(testing.TB, Output)
}

// Task is what prog next handed out.
type Task struct {
	Status string `json:"status"`
	ID     string `json:"stable_id"`
	Name   string `json:"qualified_name"`
	Claim  string `json:"claim"`
	State  string `json:"state"`
}

// Next asks for work under a name, or for one object. The returned agent
// holds what it got and passes the token to the gates.
func (a Agent) Next(t testing.TB, name string, object ...string) (Agent, Task, Output) {
	t.Helper()
	out := a.CLI(t, append([]string{"next", "--as", name}, object...)...)
	var task Task
	if out.Stdout != "" && json.Unmarshal([]byte(out.Stdout), &task) != nil {
		t.Fatalf("next: %+v", out)
	}
	a.Claim = task.Claim
	return a, task, out
}

// Gate runs a command that changes the object, with the token if it has one.
func (a Agent) Gate(t testing.TB, args ...string) Output {
	t.Helper()
	if a.Claim != "" {
		args = append(args, "--claim", a.Claim)
	}
	return a.CLI(t, args...)
}

// Attempt is one draft and what the gates said about it. Compile is nil if
// lint stopped the draft.
type Attempt struct {
	Lint    Output
	Compile *Output
}

// CLI runs one prog command with JSON output.
func (a Agent) CLI(t testing.TB, args ...string) Output {
	t.Helper()
	args = append(append([]string{"prog"}, args...), "--dir", a.Prog, "--json")
	out := a.Binary.RunIn(t, a.Dir, a.Env, args...)
	if a.Check != nil {
		a.Check(t, out)
	}
	return out
}

// Workspace asks the CLI for the object's id, as an agent would.
func (a Agent) Workspace(t testing.TB, object string) string {
	t.Helper()
	out := a.CLI(t, "context", object)
	var c struct {
		ID string `json:"stable_id"`
	}
	if out.Code != 0 && out.Code != 3 || json.Unmarshal([]byte(out.Stdout), &c) != nil || c.ID == "" {
		t.Fatalf("context %s: %+v", object, out)
	}
	return filepath.Join(a.Dir, a.Prog, c.ID)
}

// Write replaces one file of the object's workspace with ordinary modes.
func (a Agent) Write(t testing.TB, object, file, content string) {
	t.Helper()
	path := filepath.Join(a.Workspace(t, object), file)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// Translate submits the drafts in order until one compiles, and returns what
// happened to each. Later drafts stand for the agent's corrections.
func (a Agent) Translate(t testing.TB, object string, drafts ...string) []Attempt {
	t.Helper()
	var out []Attempt
	for _, sql := range drafts {
		a.Write(t, object, "target.sql", sql)
		try := Attempt{Lint: a.Gate(t, "lint", object)}
		if try.Lint.Code == 0 {
			c := a.Gate(t, "compile", object, "--config", a.Config)
			try.Compile = &c
		}
		out = append(out, try)
		if try.Compile != nil && try.Compile.Code == 0 {
			break
		}
	}
	return out
}
