package cli

import (
	"fmt"
	"strconv"
	"strings"
)

// flagValue is a typed flag target (bool, count, int, string, stringSlice).
type flagValue interface {
	Set(string) error
	Type() string
}

type flagDef struct {
	Name        string
	Shorthand   string
	Usage       string
	DefValue    string
	NoOptDefVal string
	Value       flagValue
	Changed     bool
}

type flagSet struct {
	order  []*flagDef
	byName map[string]*flagDef
	byChar map[byte]*flagDef
	actual map[string]*flagDef
	args   []string
}

func newEmptyFlagSet() *flagSet {
	return &flagSet{
		byName: make(map[string]*flagDef, 64),
		byChar: make(map[byte]*flagDef, 32),
		actual: make(map[string]*flagDef, 8),
	}
}

func (f *flagSet) add(d *flagDef) {
	f.order = append(f.order, d)
	f.byName[d.Name] = d
	if len(d.Shorthand) == 1 {
		f.byChar[d.Shorthand[0]] = d
	}
}

func (f *flagSet) Lookup(name string) *flagDef { return f.byName[name] }
func (f *flagSet) Changed(name string) bool    { d := f.byName[name]; return d != nil && d.Changed }
func (f *flagSet) NFlag() int                  { return len(f.actual) }
func (f *flagSet) Args() []string              { return f.args }

func (f *flagSet) VisitAll(fn func(*flagDef)) {
	for _, d := range f.order {
		fn(d)
	}
}

func (f *flagSet) Set(name, value string) error {
	d, ok := f.byName[name]
	if !ok {
		return fmt.Errorf("no such flag -%s", name)
	}
	if err := d.Value.Set(value); err != nil {
		return err
	}
	d.Changed = true
	f.actual[d.Name] = d
	return nil
}

type unknownFlagError struct {
	msg string
}

func (e unknownFlagError) Error() string { return e.msg }

func (f *flagSet) Parse(args []string) error {
	f.args = nil
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			f.args = append(f.args, args[i+1:]...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			f.args = append(f.args, arg)
			continue
		}
		if arg[1] == '-' {
			// Long flag: --name or --name=val
			s := arg[2:]
			name, val, hasEq := strings.Cut(s, "=")
			d, ok := f.byName[name]
			if !ok {
				return unknownFlagError{"unknown flag --" + name}
			}
			if hasEq {
				if err := d.Value.Set(val); err != nil {
					return fmt.Errorf("invalid argument %q for \"--%s\" flag: %w", val, name, err)
				}
			} else if d.NoOptDefVal != "" {
				if err := d.Value.Set(d.NoOptDefVal); err != nil {
					return fmt.Errorf("invalid argument %q for \"--%s\" flag: %w", d.NoOptDefVal, name, err)
				}
			} else {
				if i+1 >= len(args) {
					return fmt.Errorf("flag needs an argument: --%s", name)
				}
				i++
				if err := d.Value.Set(args[i]); err != nil {
					return fmt.Errorf("invalid argument %q for \"--%s\" flag: %w", args[i], name, err)
				}
			}
			d.Changed = true
			f.actual[d.Name] = d
			continue
		}

		// Short flag(s): -a, -laT, -L2, -L 2, -s=size
		shorts := arg[1:]
		for j := 0; j < len(shorts); j++ {
			c := shorts[j]
			d, ok := f.byChar[c]
			if !ok {
				if len(shorts) == 1 {
					return unknownFlagError{fmt.Sprintf("unknown flag -%c", c)}
				}
				return unknownFlagError{fmt.Sprintf("unknown flag -%c in %s", c, arg)}
			}
			if d.NoOptDefVal != "" {
				if j+1 < len(shorts) && shorts[j+1] == '=' {
					val := shorts[j+2:]
					if err := d.Value.Set(val); err != nil {
						return fmt.Errorf("invalid argument %q for \"-%c, --%s\" flag: %w", val, c, d.Name, err)
					}
					d.Changed = true
					f.actual[d.Name] = d
					break
				}
				if err := d.Value.Set(d.NoOptDefVal); err != nil {
					return fmt.Errorf("invalid argument %q for \"-%c, --%s\" flag: %w", d.NoOptDefVal, c, d.Name, err)
				}
				d.Changed = true
				f.actual[d.Name] = d
				continue
			}
			var val string
			if j+1 < len(shorts) {
				val = shorts[j+1:]
				if strings.HasPrefix(val, "=") {
					val = val[1:]
				}
			} else {
				if i+1 >= len(args) {
					return fmt.Errorf("flag needs an argument: '%c' in %s", c, arg)
				}
				i++
				val = args[i]
			}
			if err := d.Value.Set(val); err != nil {
				return fmt.Errorf("invalid argument %q for \"-%c, --%s\" flag: %w", val, c, d.Name, err)
			}
			d.Changed = true
			f.actual[d.Name] = d
			break
		}
	}
	return nil
}

// --- Flag value implementations ---

type boolVal struct{ p *bool }

func (v boolVal) Type() string { return "bool" }
func (v boolVal) Set(s string) error {
	b, err := strconv.ParseBool(s)
	if err != nil {
		return err
	}
	*v.p = b
	return nil
}

type countVal struct{ p *int }

func (v countVal) Type() string { return "count" }
func (v countVal) Set(s string) error {
	if s == "+1" || s == "true" {
		*v.p++
		return nil
	}
	if s == "false" {
		*v.p = 0
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return err
	}
	*v.p = n
	return nil
}

type intVal struct{ p *int }

func (v intVal) Type() string { return "int" }
func (v intVal) Set(s string) error {
	n, err := strconv.Atoi(s)
	if err != nil {
		return err
	}
	*v.p = n
	return nil
}

type stringVal struct{ p *string }

func (v stringVal) Type() string { return "string" }
func (v stringVal) Set(s string) error {
	*v.p = s
	return nil
}

type stringSliceVal struct {
	p       *[]string
	changed bool
}

func (v *stringSliceVal) Type() string { return "stringSlice" }
func (v *stringSliceVal) Set(s string) error {
	parts := splitComma(s)
	if !v.changed {
		*v.p = parts
		v.changed = true
	} else {
		*v.p = append(*v.p, parts...)
	}
	return nil
}

func splitComma(s string) []string {
	if s == "" {
		return nil
	}
	if !strings.ContainsRune(s, ',') {
		return []string{s}
	}
	return strings.Split(s, ",")
}

func (f *flagSet) BoolVarP(p *bool, name, short string, def bool, usage string) {
	*p = def
	f.add(&flagDef{
		Name: name, Shorthand: short, Usage: usage,
		DefValue: strconv.FormatBool(def), NoOptDefVal: "true", Value: boolVal{p},
	})
}

func (f *flagSet) BoolVar(p *bool, name string, def bool, usage string) {
	f.BoolVarP(p, name, "", def, usage)
}

func (f *flagSet) CountVarP(p *int, name, short string, usage string) {
	*p = 0
	f.add(&flagDef{
		Name: name, Shorthand: short, Usage: usage,
		DefValue: "0", NoOptDefVal: "+1", Value: countVal{p},
	})
}

func (f *flagSet) IntVarP(p *int, name, short string, def int, usage string) {
	*p = def
	f.add(&flagDef{
		Name: name, Shorthand: short, Usage: usage,
		DefValue: strconv.Itoa(def), Value: intVal{p},
	})
}

func (f *flagSet) IntVar(p *int, name string, def int, usage string) {
	f.IntVarP(p, name, "", def, usage)
}

func (f *flagSet) StringVarP(p *string, name, short string, def string, usage string) {
	*p = def
	f.add(&flagDef{
		Name: name, Shorthand: short, Usage: usage,
		DefValue: def, Value: stringVal{p},
	})
}

func (f *flagSet) StringVar(p *string, name string, def string, usage string) {
	f.StringVarP(p, name, "", def, usage)
}

func (f *flagSet) StringSliceVarP(p *[]string, name, short string, def []string, usage string) {
	*p = def
	f.add(&flagDef{
		Name: name, Shorthand: short, Usage: usage,
		DefValue: "[]", Value: &stringSliceVal{p: p},
	})
}

func isVersionOnly(args []string) bool {
	seen := false
	for _, a := range args {
		switch a {
		case "-V", "--version", "-v":
			seen = true
		case "--no-config":
		default:
			return false
		}
	}
	return seen
}
