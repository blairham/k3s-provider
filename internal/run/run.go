// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package run runs another command line, handing on its output line by line.
package run

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// tailLines is how much of a failed command's output its error repeats.
const tailLines = 10

// Stream runs bin with env added to this process's environment, calls line
// (when not nil) with every line it writes to stdout or stderr, and returns
// its error with the last lines it wrote.
func Stream(ctx context.Context, line func(string), env []string, bin string, args ...string) error {
	return StreamIn(ctx, "", line, env, bin, args...)
}

// StreamIn is Stream with the command run in dir (this process's own
// working directory when empty).
func StreamIn(ctx context.Context, dir string, line func(string), env []string, bin string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // a binary the options name
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	// A canceled command is killed, but its own children can hold the pipe.
	cmd.WaitDelay = 5 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	var tail []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			if tail = append(tail, sc.Text()); len(tail) > tailLines {
				tail = tail[1:]
			}
			if line != nil {
				line(sc.Text())
			}
		}
		_, _ = io.Copy(io.Discard, pr) //nolint:errcheck // draining a pipe whose writer is closing
	}()
	err := cmd.Run()
	_ = pw.Close() //nolint:errcheck // a pipe writer's Close never fails
	<-done
	if err != nil {
		return fmt.Errorf("%s %s: %w\n%s", filepath.Base(bin), strings.Join(args, " "), err, strings.Join(tail, "\n"))
	}
	return nil
}
