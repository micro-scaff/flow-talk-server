// The test runner preserves Go's test output and rejects runs without a named pass.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
)

func main() {
	os.Exit(runTests(os.Args[1:]))
}

func runTests(arguments []string) int {
	goArgs := append(make([]string, 0, len(arguments)+2), "test", "-json")
	rawJSON := false
	for _, argument := range arguments {
		switch argument {
		case "-json", "-json=true", "-json=false":
			rawJSON = argument != "-json=false"
		default:
			goArgs = append(goArgs, argument)
		}
	}

	cmd := exec.Command("go", goArgs...)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	passed, readErr := forwardOutput(stdout, rawJSON)
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() > 0 {
			return exitErr.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if readErr != nil {
		fmt.Fprintln(os.Stderr, readErr)
		return 1
	}
	if !passed {
		fmt.Fprintln(os.Stderr, "No named Go test passed")
		return 1
	}
	return 0
}

func forwardOutput(stdout io.Reader, rawJSON bool) (bool, error) {
	reader := bufio.NewReader(stdout)
	passed := false
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) != 0 {
			var event struct{ Action, Test, Output string }
			parseErr := json.Unmarshal(line, &event)
			passed = passed || (parseErr == nil && event.Action == "pass" && event.Test != "")
			if rawJSON || parseErr != nil {
				os.Stdout.Write(line)
			} else {
				os.Stdout.WriteString(event.Output)
			}
		}
		if errors.Is(err, io.EOF) {
			return passed, nil
		}
		if err != nil {
			return passed, err
		}
	}
}
