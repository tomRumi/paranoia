package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain doubles as the supervisor of TestAnEngineDiesWithItsSupervisor: run with CHAOS_TEST_SUPERVISOR=<dir>, the test binary starts one engine the way the soak does
// (Env.startEngine) and then waits for ever, so the test can kill it the hard way.
func TestMain(m *testing.M) {
	if dir := os.Getenv("CHAOS_TEST_SUPERVISOR"); dir != "" {
		e := &Env{Dir: dir, Bin: dir, Inst: "orphan-test", Podman: "podman", DSN: "x", RunDir: dir}
		e.startEngine(context.Background(), &Engine{i: 0, port: 1})
		select {}
	}
	os.Exit(m.Run())
}

func gone(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return true
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat") // a zombie nobody has reaped yet is dead
	return err == nil && strings.Contains(string(b), ") Z ")
}

// The soak's engines run in a process group of their own (the injector signals the group), so a SIGKILL of the supervisor used to leave them for ever: they held the web port and the
// advisory lock of the next run of the same tag (slice-5 review, point iii). The owner's death must take them with it.
func TestAnEngineDiesWithItsSupervisor(t *testing.T) {
	dir := t.TempDir()
	pidf := filepath.Join(dir, "engine.pid")
	if err := os.WriteFile(filepath.Join(dir, "engd"), []byte("#!/bin/sh\necho $$ > "+pidf+"\nexec sleep 300\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sup := exec.Command(os.Args[0])
	sup.Env = append(os.Environ(), "CHAOS_TEST_SUPERVISOR="+dir)
	if err := sup.Start(); err != nil {
		t.Fatal(err)
	}
	defer sup.Process.Kill()
	var pid int
	for i := 0; i < 100 && pid == 0; i++ {
		if b, err := os.ReadFile(pidf); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pid == 0 || gone(pid) {
		t.Fatalf("the engine did not start (pid %d)", pid)
	}
	defer syscall.Kill(-pid, syscall.SIGKILL) // never leave it behind, whatever the result
	sup.Process.Kill()
	sup.Wait()
	for i := 0; i < 60 && !gone(pid); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if !gone(pid) {
		t.Fatalf("the engine (pid %d) is still running after its supervisor was killed", pid)
	}
}
