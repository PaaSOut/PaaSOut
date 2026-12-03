// Package commands is PaaSOut's single command registry. Each capability is defined once here
// (input struct, effect, docs, examples, Run) and the CLI, the MCP server and the docs are
// generated from it, so a person and an agent always have exactly the same powers.
package commands

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// SchemaVersion of every result and error envelope.
const SchemaVersion = "1"

// Effect is what running a command can do. Commands that create, cost money or destroy need an
// approved plan.
type Effect string

const (
	EffectRead        Effect = "read"        // reads only (local files, provider APIs, servers)
	EffectPlan        Effect = "plan"        // reads, and writes a plan file locally
	EffectLocal       Effect = "local"       // writes local files only
	EffectCreate      Effect = "create"      // changes a server
	EffectCostsMoney  Effect = "costs-money" // may create billable resources
	EffectDestructive Effect = "destructive" // removes things
	EffectApprove     Effect = "approve"     // a person's approval: CLI only, never an MCP tool
)

// NeedsApproval reports whether the effect requires an approved plan.
func (e Effect) NeedsApproval() bool {
	return e == EffectCreate || e == EffectCostsMoney || e == EffectDestructive
}

// Example is one usage example.
type Example struct {
	Description string `json:"description"`
	CLI         string `json:"cli"`
}

// Command is one capability.
type Command struct {
	Name        string    `json:"name"` // words separated by spaces, e.g. "servers list"
	Summary     string    `json:"summary"`
	Description string    `json:"description,omitempty"`
	Effect      Effect    `json:"effect"`
	Examples    []Example `json:"examples,omitempty"`
	// CLIOnly commands are not offered as MCP tools.
	CLIOnly bool `json:"cli_only,omitempty"`
	// Input is a pointer to a zero input struct; its fields define flags, schema and docs.
	Input any                                                        `json:"-"`
	Run   func(ctx context.Context, e *Env, in any) (*Result, error) `json:"-"`
}

// Tool is the MCP tool name.
func (c *Command) Tool() string { return strings.ReplaceAll(c.Name, " ", "_") }

// NewInput returns a fresh pointer to the command's input struct.
func (c *Command) NewInput() any {
	if c.Input == nil {
		return &struct{}{}
	}
	return reflect.New(reflect.TypeOf(c.Input).Elem()).Interface()
}

// Schema is the JSON Schema of the input.
func (c *Command) Schema() (*jsonschema.Schema, error) {
	t := reflect.TypeOf(c.NewInput()).Elem()
	s, err := jsonschema.ForType(t, &jsonschema.ForOptions{})
	if err != nil {
		return nil, err
	}
	s.AdditionalProperties = &jsonschema.Schema{Not: &jsonschema.Schema{}}
	return s, nil
}

// Field describes one input field (for the CLI and docs).
type Field struct {
	Name       string `json:"name"`       // json name
	Flag       string `json:"flag"`       // CLI flag, e.g. "env-file"
	Positional bool   `json:"positional"` // taken as the first CLI argument
	Type       string `json:"type"`       // string, bool, int, []string
	Required   bool   `json:"required"`
	Doc        string `json:"doc"`
	Index      []int  `json:"-"`
}

// Fields lists the input fields.
func (c *Command) Fields() []Field {
	t := reflect.TypeOf(c.NewInput()).Elem()
	var out []Field
	for _, f := range reflect.VisibleFields(t) {
		if f.Anonymous || !f.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		typ := f.Type.Kind().String()
		if f.Type.Kind() == reflect.Slice {
			typ = "[]" + f.Type.Elem().Kind().String()
		}
		out = append(out, Field{
			Name: name, Flag: strings.ReplaceAll(name, "_", "-"),
			Positional: f.Tag.Get("cli") == "arg",
			Type:       typ,
			Required:   !strings.Contains(opts, "omitempty"),
			Doc:        f.Tag.Get("jsonschema"),
			Index:      f.Index,
		})
	}
	return out
}

var registry = map[string]*Command{}

// Register adds a command.
func Register(c *Command) {
	if _, dup := registry[c.Name]; dup {
		panic("duplicate command " + c.Name)
	}
	registry[c.Name] = c
}

// All returns every command, sorted by name.
func All() []*Command {
	out := make([]*Command, 0, len(registry))
	for _, c := range registry {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get returns a command by CLI name or MCP tool name.
func Get(name string) (*Command, bool) {
	if c, ok := registry[name]; ok {
		return c, true
	}
	c, ok := registry[strings.ReplaceAll(name, "_", " ")]
	return c, ok
}

// Result is what every command returns, in every interface.
type Result struct {
	SchemaVersion string `json:"schema_version"`
	Command       string `json:"command"`
	OK            bool   `json:"ok"`
	// Summary is short, plain text for a person or an agent's context window.
	Summary string `json:"summary"`
	Data    any    `json:"data,omitempty"`
	// Next lists the logical next steps with their arguments filled in.
	Next []Next `json:"next,omitempty"`
}

// Next is a suggested follow-up, as both a CLI line and an MCP tool call.
type Next struct {
	Why  string         `json:"why"`
	CLI  string         `json:"cli"`
	Tool string         `json:"tool,omitempty"`
	Args map[string]any `json:"args,omitempty"`
	// HumanOnly marks steps an agent must hand to a person (approvals).
	HumanOnly bool `json:"human_only,omitempty"`
}

// Error is a failure written so an agent (or person) can fix it without guessing.
type Error struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	Hint         string `json:"hint,omitempty"`
	RetryCommand string `json:"retry_command,omitempty"`
	Exit         int    `json:"-"`
}

func (e *Error) Error() string { return e.Message }

// Exit codes.
const (
	ExitError         = 1
	ExitUsage         = 2
	ExitNeedsApproval = 3
	ExitStalePlan     = 4
	ExitBlocked       = 5
	ExitRemote        = 6
)

// Errorf builds an Error.
func Errorf(code string, exit int, hint, format string, a ...any) *Error {
	return &Error{Code: code, Exit: exit, Hint: hint, Message: fmt.Sprintf(format, a...)}
}

// AsError converts any error to an *Error.
func AsError(err error) *Error {
	if e, ok := err.(*Error); ok {
		return e
	}
	type hinter interface{ Hint() string }
	out := &Error{Code: "ERROR", Message: err.Error(), Exit: ExitError}
	if h, ok := err.(hinter); ok {
		out.Hint = h.Hint()
		out.Code = "REMOTE_ERROR"
		out.Exit = ExitRemote
	}
	return out
}

// Validate checks required inputs are present, naming them the way the caller sees them.
func (c *Command) Validate(in any, via Interface) error {
	v := reflect.ValueOf(in).Elem()
	for _, f := range c.Fields() {
		if !f.Required {
			continue
		}
		if v.FieldByIndex(f.Index).IsZero() {
			name := "--" + f.Flag
			if via == ViaMCP || via == ViaUI {
				name = f.Name
			} else if f.Positional {
				name = "<" + f.Name + ">"
			}
			return &Error{Code: "MISSING_INPUT", Exit: ExitUsage, Message: fmt.Sprintf("%s needs %s: %s", c.Name, name, f.Doc),
				Hint: "see `paasout " + c.Name + " --help` or `paasout schema " + c.Name + "`"}
		}
	}
	return nil
}
