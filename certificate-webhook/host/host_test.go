package host

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// This test binary is also the module: it behaves as the name it was given.
func TestMain(m *testing.M) {
	if name, ok := strings.CutPrefix(filepath.Base(os.Args[0]), "flui-provider-"); ok {
		behave(name)
		return
	}
	os.Exit(m.Run())
}

func behave(name string) {
	hello := protocol.Hello{Provider: name, Version: "1.0.0", Contract: protocol.Version}
	if name == "impostor" {
		hello.Provider = "honest"
	}
	if name == "mute" {
		time.Sleep(time.Minute)
	}
	say := func(id string, result any) {
		line, _ := json.Marshal(map[string]any{"id": id, "result": result})
		fmt.Println(string(line))
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var req protocol.Request
		_ = json.Unmarshal(in.Bytes(), &req)
		if req.Method == "hello" {
			say(req.ID, hello)
			continue
		}
		switch name {
		case "honest":
			where, _ := os.Getwd()
			say("another", "not for this call")
			say(req.ID, map[string]any{"args": os.Args[1:], "env": os.Environ(), "cwd": where, "timeoutMs": req.TimeoutMs, "secrets": req.Connection.Secrets})
		case "garbled":
			fmt.Println("this is not JSON")
		case "endless":
			for {
				fmt.Print(strings.Repeat("x", 1<<20))
			}
		case "quitter":
			os.Exit(3)
		}
	}
	if name == "stubborn" {
		time.Sleep(time.Minute)
	}
}

type fixture struct{ folder, id, version, descriptor string }

func (f fixture) place(t *testing.T) {
	t.Helper()
	home := filepath.Join(f.folder, f.id, f.version)
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Not a copy: Linux refuses to run a file another test's child still holds open for writing.
	err = os.Link(self, filepath.Join(home, "flui-provider-"+f.id))
	if err == nil {
		err = os.WriteFile(filepath.Join(home, "descriptor.json"), []byte(f.descriptor), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func described(id string, methods ...string) string {
	raw, _ := json.Marshal(contract.Descriptor{ID: id, Contract: protocol.Version, Methods: methods})
	return string(raw)
}

func start(t *testing.T, id string, allowed time.Duration) (*Session, context.Context, error) {
	t.Helper()
	folder := t.TempDir()
	fixture{folder, id, "1.0.0", described(id, needed...)}.place(t)
	l, err := Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	m, err := l.Find(id)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), allowed)
	t.Cleanup(cancel)
	s, err := m.Start(ctx)
	if s != nil {
		t.Cleanup(s.Close)
	}
	return s, ctx, err
}

func TestSecretsTravelOnStandardInputOnly(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	s, ctx, err := start(t, "honest", 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Args, Env []string
		Cwd       string
		TimeoutMs int
		Secrets   map[string]string
	}
	c := &protocol.Connection{Secrets: map[string]string{"token": "a-secret-value"}}
	if err := s.Call(ctx, "dns.records", c, struct{}{}, &got); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got.Args) != "[serve]" || len(got.Env) != 0 || got.Cwd != "/" || got.Secrets["token"] != "a-secret-value" {
		t.Fatalf("%+v", got)
	}
	if got.TimeoutMs <= 0 || got.TimeoutMs > 17_000 {
		t.Fatalf("the module was given %d ms", got.TimeoutMs)
	}
}

func TestModulesThatMisbehave(t *testing.T) {
	for id, want := range map[string]string{
		"garbled": "not JSON", "endless": "more than it may", "quitter": "without an answer", "stubborn": "in time",
	} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			s, ctx, err := start(t, id, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			err = s.Call(ctx, "dns.records", nil, struct{}{}, nil)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%v does not say %q", err, want)
			}
			begin := time.Now()
			s.Close()
			if took := time.Since(begin); took > closeGrace+2*time.Second || s.cmd.ProcessState == nil {
				t.Fatalf("still there after %s", took)
			}
		})
	}
	for id, want := range map[string]string{"impostor": "answered as honest", "mute": "in time"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			if _, _, err := start(t, id, 2*time.Second); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%v does not say %q", err, want)
			}
		})
	}
}

func TestLibraryIsAClosedList(t *testing.T) {
	folder := t.TempDir()
	fixture{folder, "honest", "1.0.0", described("honest", needed...)}.place(t)
	l, err := Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "other", "Honest", "honest ", "../honest", "honest/1.0.0", "/bin/sh", ".", "honest\x00"} {
		if m, err := l.Find(name); err == nil || m.path != "" {
			t.Errorf("%q was found: %+v", name, m)
		}
	}
	if m, err := l.Find("honest"); err != nil || !strings.HasPrefix(m.path, folder) {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestLibraryRefusesWhatItCannotRun(t *testing.T) {
	old := strings.Replace(described("old", needed...), `"contract":"`+protocol.Version, `"contract":"0.0`, 1)
	for name, all := range map[string][]fixture{
		"nothing":          {},
		"another name":     {{id: "honest", version: "1.0.0", descriptor: described("other", needed...)}},
		"a path":           {{id: "honest", version: "1.0.0", descriptor: described("../honest", needed...)}},
		"another contract": {{id: "old", version: "1.0.0", descriptor: old}},
		"without DNS":      {{id: "honest", version: "1.0.0", descriptor: described("honest", "dns.records")}},
		"two versions": {{id: "honest", version: "1.0.0", descriptor: described("honest", needed...)},
			{id: "honest", version: "1.1.0", descriptor: described("honest", needed...)}},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			for _, f := range all {
				f.folder = folder
				f.place(t)
			}
			if l, err := Open(folder); err == nil {
				t.Fatalf("accepted: %v", l.Providers())
			}
		})
	}
}
