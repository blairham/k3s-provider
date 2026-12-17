// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"errors"
	"fmt"
	"io"

	"github.com/hashicorp/cli"
	flags "github.com/jessevdk/go-flags"
)

// Meta is embedded in every command: the UI and the raw streams.
type Meta struct {
	UI       cli.Ui
	Out, Err io.Writer
}

// Parse parses args into opts (nil for a command without options) and
// reports usage errors itself, pointing at the command's help.
func (m Meta) Parse(name string, opts any, args []string) ([]string, bool) {
	if opts == nil {
		opts = &struct{}{}
	}
	p := flags.NewParser(opts, flags.PassDoubleDash)
	rest, err := p.ParseArgs(normaliseFlags(args))
	if err != nil {
		msg := err.Error()
		var fe *flags.Error
		if errors.As(err, &fe) {
			msg = fe.Message
		}
		m.UI.Error(fmt.Sprintf("%s\nRun '%s %s -help' for usage.", msg, Name, name))
		return nil, false
	}
	return rest, true
}

// normaliseFlags accepts Nomad's single-dash long options (-context=x) as well
// as --context. A single letter stays a short option. Everything after "--"
// is left alone.
func normaliseFlags(args []string) []string {
	out := make([]string, 0, len(args))
	for i, a := range args {
		if a == "--" {
			return append(out, args[i:]...)
		}
		if len(a) > 2 && a[0] == '-' && a[1] != '-' && a[2] != '=' {
			a = "-" + a
		}
		out = append(out, a)
	}
	return out
}
