package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const runMain = "INWX_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) != "" {
		os.Args = []string{"inwx", "version"}
		main()
	}
	os.Exit(m.Run())
}

// A closed pipe must reach the CLI as an error instead of ending the process,
// because a write may already have happened.
func TestClosedPipeIsReported(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	command := exec.Command(os.Args[0])
	command.Env = append(os.Environ(), runMain+"=1")
	command.Stdout, command.Stderr = writer, &stderr
	_ = command.Run()
	if command.ProcessState.ExitCode() != 4 || !strings.Contains(stderr.String(), "write output") {
		t.Fatalf("%v, stderr=%q", command.ProcessState, stderr.String())
	}
}
