package main

import (
	"context"
	"strconv"
	"strings"
	"sync"

	"mvdan.cc/sh/v3/interp"
)

// failingLineHandler is what makes the test ERR trap (buildscript.failingLineTrap)
// name the failing command under OUR interpreter.
//
// ⛔ THE TRAP READ `$LINENO` AND `$BASH_COMMAND`, AND NEITHER MEANS WHAT IT DOES
// IN BASH HERE (go-zpkg/zpkb#572 shipped it; seed pass 1k printed
// `zpkb test: line 1 exited 1: ` with an empty command, and `BASH_COMMAND:
// unbound variable` under set -u). Tests run under mvdan.cc/sh, not bash: its
// trap callback is parsed as a file of its own, so `$LINENO` is the line OF THE
// TRAP STRING (always 1), and it has no BASH_COMMAND at all. The local test of
// #572 ran real bash, which has both, so it passed for a reason the CI runner
// did not share.
//
// The interpreter does hand a call handler the source position of every simple
// command. This one remembers the last command called and answers the pseudo
// command `__zpkb_where line|cmd` from it, by rewriting the call into
// `printf`. The pseudo command exists only here; under real bash the trap falls
// back to $LINENO and $BASH_COMMAND.
func failingLineHandler() interp.RunnerOption {
	var (
		mu       sync.Mutex
		line     uint
		text     string
		reported bool // the command in text has already been named
		inTrap   bool // between the first pseudo command and `end`: remember nothing
	)
	return interp.CallHandler(func(ctx context.Context, args []string) ([]string, error) {
		// The interpreter calls the handler only for a command that has a name.
		mu.Lock()
		defer mu.Unlock()
		if args[0] == "__zpkb_where" && len(args) == 2 {
			inTrap = true
			switch args[1] {
			case "fresh":
				v := "0"
				if !reported {
					v = "1"
				}
				reported = true
				return []string{"printf", "%s", v}, nil
			case "line":
				return []string{"printf", "%s", strconv.FormatUint(uint64(line), 10)}, nil
			case "cmd":
				return []string{"printf", "%s", text}, nil
			case "end":
				inTrap = false
				return []string{"true"}, nil
			}
		}
		if inTrap {
			return args, nil
		}
		if pos := interp.HandlerCtx(ctx).Pos; pos.IsValid() {
			reported = false
			line = pos.Line()
			text = strings.Join(args, " ")
		}
		return args, nil
	})
}
