package main

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// arity is how many values an option takes.
type arity int

const (
	none arity = iota
	one
	many // one or more
	some // any number
)

type opt struct {
	name  string
	short byte
	args  arity
	as    string // the option this one is another name for
	help  string
}

func (o *opt) key() string {
	if o.as != "" {
		return o.as
	}
	return o.name
}

// A negative number is a value, not an option.
var negative = regexp.MustCompile(`^-\d+$`)

func isValue(arg string) bool { return !strings.HasPrefix(arg, "-") || negative.MatchString(arg) }

// parse reads options the way argparse does: values follow their option or an
// equals sign, short flags combine, and a long name may be cut short.
func parse(prog string, opts []opt, args []string) (map[string][]string, error) {
	set := map[string][]string{}
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		bad := failf(-2, "Parameter '%s' is invalid. Run '%s -h' for more info.", arg, prog)
		if isValue(arg) || arg == "-" {
			return nil, bad
		}
		var o *opt
		var glued string // a value written in the same argument
		hasGlued := false
		if name, ok := strings.CutPrefix(arg, "--"); ok {
			name, glued, hasGlued = strings.Cut(name, "=")
			if o = long(opts, strings.ToLower(name)); o == nil {
				return nil, bad
			}
		} else {
			for rest := arg[1:]; rest != ""; {
				i := slices.IndexFunc(opts, func(o opt) bool { return o.short == rest[0] })
				if i < 0 {
					return nil, bad
				}
				if o, rest = &opts[i], rest[1:]; o.args == none {
					set[o.key()] = nil
				} else if rest != "" {
					glued, hasGlued, rest = strings.TrimPrefix(rest, "="), true, ""
				}
			}
		}
		var values []string
		switch {
		case hasGlued && o.args == none:
			return nil, bad
		case hasGlued:
			values = []string{glued}
		case o.args != none:
			n := 0
			for n < len(args) && isValue(args[n]) && (n == 0 || o.args != one) {
				n++
			}
			values, args = args[:n], args[n:]
			if n == 0 && o.args != some {
				return nil, failf(-6, "Parameter '%s' requires a value. Run '--help' for more info.", arg)
			}
		}
		set[o.key()] = values
	}
	return set, nil
}

// long finds an option by its name or by a start only it has.
func long(opts []opt, name string) *opt {
	var found *opt
	for i, o := range opts {
		switch {
		case !strings.HasPrefix(o.name, name) || name == "":
		case o.name == name:
			return &opts[i]
		case found != nil:
			return nil
		default:
			found = &opts[i]
		}
	}
	return found
}

func describe(out io.Writer, opts []opt) error {
	for _, o := range opts {
		form := "    --" + o.name
		if o.short != 0 {
			form = fmt.Sprintf("-%c, --%s", o.short, o.name)
		}
		if _, err := fmt.Fprintf(out, "    %-26s %s\n", form, o.help); err != nil {
			return err
		}
	}
	return nil
}
