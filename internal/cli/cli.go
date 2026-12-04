// Package cli is PaaSOut's command line, generated from the command registry: every command's
// flags, help, validation and output come from its definition, so the CLI and the MCP tools
// can't drift apart.
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/hillelcoren/paasout/internal/commands"
	"github.com/hillelcoren/paasout/internal/secrets"
	"github.com/hillelcoren/paasout/internal/version"
)

// Globals are flags every command accepts.
type Globals struct {
	JSON           bool
	Events         bool
	NonInteractive bool
	Approve        commands.ApproveMode
	Help           bool
}

// IO is where the CLI reads and writes (swappable in tests).
type IO struct {
	In       io.Reader
	Out, Err io.Writer
	// TTY reports whether a person is at the terminal.
	TTY bool
}

// Run executes the CLI and returns the process exit code.
func Run(ctx context.Context, args []string, io IO) int {
	g, rest, err := parseGlobals(args)
	if err != nil {
		return fail(io, g, commands.AsError(err))
	}
	if len(rest) == 0 {
		fmt.Fprint(io.Out, overview())
		return 0
	}
	if rest[0] == "help" {
		if len(rest) == 1 {
			fmt.Fprint(io.Out, overview())
			return 0
		}
		rest = append(rest[1:], "--help")
	}
	if rest[0] == "--version" {
		rest = []string{"version"}
	}
	cmd, argv := lookup(rest)
	if cmd == nil {
		return fail(io, g, &commands.Error{Code: "UNKNOWN_COMMAND", Exit: commands.ExitUsage,
			Message: fmt.Sprintf("unknown command %q", strings.Join(rest, " ")), Hint: "run `paasout` to list commands"})
	}
	in, help, err := parseFlags(cmd, argv, &g)
	if err != nil {
		return fail(io, g, commands.AsError(err))
	}
	if help || g.Help {
		fmt.Fprint(io.Out, commandHelp(cmd))
		return 0
	}
	if err := cmd.Validate(in, commands.ViaCLI); err != nil {
		return fail(io, g, commands.AsError(err))
	}
	interactive := io.TTY && !g.NonInteractive && !g.JSON && !g.Events
	env := &commands.Env{
		Via: commands.ViaCLI, Interactive: interactive, Approve: g.Approve, Redactor: &secrets.Redactor{},
		Emit: emitter(io, g),
	}
	if env.Approve == "" {
		env.Approve = commands.ApproveTerminal
	}
	if interactive {
		reader := bufio.NewReader(io.In)
		env.Confirm = func(q string) bool {
			fmt.Fprintf(io.Err, "%s [y/N] ", q)
			line, _ := reader.ReadString('\n')
			line = strings.ToLower(strings.TrimSpace(line))
			return line == "y" || line == "yes"
		}
	}
	res, err := cmd.Run(ctx, env, in)
	if err != nil {
		return fail(io, g, env.RedactError(err))
	}
	res.SchemaVersion, res.Command = commands.SchemaVersion, cmd.Name
	if g.JSON || g.Events {
		writeJSON(io.Out, g.Events, map[string]any{"type": "result", "result": res}, res)
	} else {
		fmt.Fprintln(io.Out, res.Summary)
		if len(res.Next) > 0 {
			fmt.Fprintln(io.Out, "\nNext:")
			for _, n := range res.Next {
				who := ""
				if n.HumanOnly {
					who = " (a person)"
				}
				fmt.Fprintf(io.Out, "  %s%s\n    %s\n", n.Why, who, n.CLI)
			}
		}
	}
	if !res.OK {
		return commands.ExitError
	}
	return 0
}

func parseGlobals(args []string) (Globals, []string, error) {
	g := Globals{}
	var rest []string
	for _, a := range args {
		switch {
		case a == "--json":
			g.JSON = true
		case a == "--events":
			g.Events = true
		case a == "--non-interactive":
			g.NonInteractive = true
		case strings.HasPrefix(a, "--approve="):
			m := commands.ApproveMode(strings.TrimPrefix(a, "--approve="))
			if m != commands.ApproveTerminal && m != commands.ApprovePlanFile && m != commands.ApproveAuto {
				return g, nil, &commands.Error{Code: "BAD_FLAG", Exit: commands.ExitUsage, Message: "--approve must be terminal, plan-file or auto"}
			}
			g.Approve = m
		case a == "-h":
			g.Help = true
		default:
			rest = append(rest, a)
		}
	}
	return g, rest, nil
}

// lookup finds the longest command name matching the leading words.
func lookup(args []string) (*commands.Command, []string) {
	for n := 2; n >= 1; n-- {
		if len(args) < n {
			continue
		}
		words := args[:n]
		if strings.HasPrefix(words[len(words)-1], "-") {
			continue
		}
		if c, ok := commands.Get(strings.Join(words, " ")); ok {
			return c, args[n:]
		}
	}
	return nil, nil
}

func parseFlags(cmd *commands.Command, argv []string, g *Globals) (any, bool, error) {
	in := cmd.NewInput()
	v := reflect.ValueOf(in).Elem()
	fields := cmd.Fields()
	byFlag := map[string]commands.Field{}
	var positional *commands.Field
	for i := range fields {
		byFlag[fields[i].Flag] = fields[i]
		if fields[i].Positional && positional == nil {
			positional = &fields[i]
		}
	}
	usage := func(format string, a ...any) error {
		return &commands.Error{Code: "BAD_FLAG", Exit: commands.ExitUsage, Message: fmt.Sprintf(format, a...),
			Hint: "see `paasout " + cmd.Name + " --help`"}
	}
	gotPositional := false
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--help" {
			return in, true, nil
		}
		if a == "-o" {
			a = "--out"
		}
		if !strings.HasPrefix(a, "--") {
			if positional == nil || gotPositional {
				return nil, false, usage("unexpected argument %q", a)
			}
			v.FieldByIndex(positional.Index).SetString(a)
			gotPositional = true
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		f, ok := byFlag[name]
		if !ok {
			return nil, false, usage("unknown flag --%s for %s; flags: %s", name, cmd.Name, flagList(fields))
		}
		fv := v.FieldByIndex(f.Index)
		switch fv.Kind() {
		case reflect.Bool:
			b := true
			if hasVal {
				var err error
				if b, err = strconv.ParseBool(val); err != nil {
					return nil, false, usage("--%s takes true or false", name)
				}
			}
			fv.SetBool(b)
			continue
		}
		if !hasVal {
			if i+1 >= len(argv) {
				return nil, false, usage("--%s needs a value", name)
			}
			i++
			val = argv[i]
		}
		switch fv.Kind() {
		case reflect.String:
			fv.SetString(val)
		case reflect.Int:
			n, err := strconv.Atoi(val)
			if err != nil {
				return nil, false, usage("--%s takes a number", name)
			}
			fv.SetInt(int64(n))
		case reflect.Float64:
			n, err := strconv.ParseFloat(strings.TrimPrefix(val, "$"), 64)
			if err != nil || math.IsInf(n, 0) || math.IsNaN(n) {
				return nil, false, usage("--%s takes a number", name)
			}
			fv.SetFloat(n)
		case reflect.Slice:
			fv.Set(reflect.Append(fv, reflect.ValueOf(val)))
		default:
			return nil, false, usage("--%s: unsupported flag type %s", name, fv.Kind())
		}
	}
	return in, false, nil
}

func flagList(fields []commands.Field) string {
	var out []string
	for _, f := range fields {
		if !f.Positional {
			out = append(out, "--"+f.Flag)
		}
	}
	return strings.Join(out, ", ")
}

func emitter(io IO, g Globals) func(commands.Event) {
	var mu sync.Mutex
	return func(ev commands.Event) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case g.Events:
			writeJSON(io.Out, true, map[string]any{"type": "event", "event": ev}, nil)
		case g.JSON:
			// quiet: only the result goes to stdout
		case ev.Level == "output":
			fmt.Fprintf(io.Err, "    %s\n", ev.Message)
		default:
			fmt.Fprintf(io.Err, "• %s\n", ev.Message)
		}
	}
}

func writeJSON(w io.Writer, ndjson bool, envelope any, plain any) {
	var data []byte
	if ndjson {
		data, _ = json.Marshal(envelope)
	} else {
		data, _ = json.MarshalIndent(plain, "", "  ")
	}
	fmt.Fprintln(w, string(data))
}

func fail(io IO, g Globals, e *commands.Error) int {
	if e.Exit == 0 {
		e.Exit = commands.ExitError
	}
	if g.JSON || g.Events {
		env := map[string]any{"schema_version": commands.SchemaVersion, "ok": false, "error": e}
		if g.Events {
			writeJSON(io.Out, true, map[string]any{"type": "error", "error": e}, nil)
		} else {
			writeJSON(io.Out, false, nil, env)
		}
		return e.Exit
	}
	fmt.Fprintf(io.Err, "error: %s\n", e.Message)
	if e.Hint != "" {
		fmt.Fprintf(io.Err, "hint: %s\n", e.Hint)
	}
	if e.RetryCommand != "" {
		fmt.Fprintf(io.Err, "then: %s\n", e.RetryCommand)
	}
	return e.Exit
}

func overview() string {
	var b strings.Builder
	b.WriteString("paasout " + version.Version + ": move apps off a PaaS onto your own server (new or existing), then step away.\n\n")
	b.WriteString("Usage: paasout <command> [arguments] [flags]\n\nCommands:\n")
	for _, c := range commands.All() {
		fmt.Fprintf(&b, "  %-16s %s\n", c.Name, c.Summary)
	}
	b.WriteString("  mcp              Serve every command as an MCP tool over stdio (for Claude and other agents)\n")
	b.WriteString(`
Global flags:
  --json             print one JSON result (or error) on stdout; never prompts
  --events           stream NDJSON progress events and the result on stdout; never prompts
  --non-interactive  never prompt; a missing answer is an error naming the flag
  --approve=MODE     terminal (default), plan-file, or auto

Start with:
  paasout ui                   move an app step by step in your browser
  paasout analyze <app>        see what moving an app takes (changes nothing)
Docs: paasout docs getting-started
`)
	return b.String()
}

func commandHelp(c *commands.Command) string {
	var b strings.Builder
	fmt.Fprintf(&b, "paasout %s: %s\n", c.Name, c.Summary)
	if c.Description != "" {
		fmt.Fprintf(&b, "\n%s\n", c.Description)
	}
	usage := "paasout " + c.Name
	for _, f := range c.Fields() {
		if f.Positional {
			usage += " <" + f.Name + ">"
		}
	}
	fmt.Fprintf(&b, "\nUsage: %s [flags]\nEffect: %s", usage, c.Effect)
	if c.Effect.NeedsApproval() {
		b.WriteString(" (needs a person's approval)")
	}
	b.WriteString("\n")
	if fields := c.Fields(); len(fields) > 0 {
		b.WriteString("\nArguments and flags:\n")
		for _, f := range fields {
			name := "--" + f.Flag
			if f.Positional {
				name = "<" + f.Name + ">"
			}
			if f.Type != "bool" && !f.Positional {
				name += " " + strings.ToUpper(f.Type)
			}
			req := ""
			if f.Required {
				req = " (required)"
			}
			fmt.Fprintf(&b, "  %-24s %s%s\n", name, f.Doc, req)
		}
	}
	if len(c.Examples) > 0 {
		b.WriteString("\nExamples:\n")
		for _, ex := range c.Examples {
			fmt.Fprintf(&b, "  # %s\n  %s\n", ex.Description, ex.CLI)
		}
	}
	if !c.CLIOnly {
		fmt.Fprintf(&b, "\nMCP tool: %s\n", c.Tool())
	}
	return b.String()
}

// IsTTY reports whether f is a terminal.
func IsTTY(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
