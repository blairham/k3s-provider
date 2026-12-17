// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"reflect"
	"strings"
	"testing"
)

func TestStreamHandsOnLinesAndQuotesAFailure(t *testing.T) {
	var got []string
	line := func(s string) { got = append(got, s) }
	if err := Stream(
		t.Context(),
		line,
		[]string{"K3SP_X=1"},
		"/bin/sh",
		"-c",
		`echo out $K3SP_X; echo err >&2`,
	); err != nil {
		t.Fatal(err)
	}
	if want := []string{"out 1", "err"}; !reflect.DeepEqual(got, want) {
		t.Errorf("lines %q, want %q", got, want)
	}
	err := Stream(t.Context(), nil, nil, "/bin/sh", "-c", `echo why it failed; exit 3`)
	if err == nil || !strings.Contains(err.Error(), "why it failed") || !strings.Contains(err.Error(), "exit status 3") {
		t.Errorf("err %v, want the status and the output", err)
	}
}
