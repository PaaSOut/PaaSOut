package commands

import (
	"fmt"
	"regexp"
	"time"

	"github.com/hillelcoren/paasout/internal/secrets"
)

// Interface says who is calling.
type Interface string

const (
	ViaCLI Interface = "cli"
	ViaMCP Interface = "mcp"
)

// ApproveMode says how create/costs-money/destructive steps are approved.
type ApproveMode string

const (
	// ApproveTerminal: a person confirms in the terminal, or has run `paasout approve` on the plan.
	ApproveTerminal ApproveMode = "terminal"
	// ApprovePlanFile: the plan must have been approved with `paasout approve` (default for MCP).
	ApprovePlanFile ApproveMode = "plan-file"
	// ApproveAuto: no approval step (an explicit opt-in, e.g. CI or `paasout mcp --approve=auto`).
	ApproveAuto ApproveMode = "auto"
)

// Event is a progress update.
type Event struct {
	Time    time.Time `json:"time"`
	Step    string    `json:"step,omitempty"`
	Message string    `json:"message"`
	Level   string    `json:"level,omitempty"` // info, warn, output
}

// Env is the context a command runs in.
type Env struct {
	Via         Interface
	Interactive bool // a person at a terminal can answer prompts
	Approve     ApproveMode
	// Confirm asks a person a yes/no question (nil when not interactive).
	Confirm func(question string) bool
	// Emit sends a progress event (never nil).
	Emit     func(Event)
	Redactor *secrets.Redactor
}

// Progress emits an info event.
func (e *Env) Progress(step, format string, a ...any) {
	e.Emit(Event{Time: time.Now().UTC(), Step: step, Message: fmt.Sprintf(format, a...), Level: "info"})
}

// ansiRe matches terminal colour and cursor codes, which remote tools print even without a TTY.
var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\x07]*\x07|\r`)

// Output emits a line of remote output: colour codes stripped, secrets redacted.
func (e *Env) Output(step, line string) {
	e.Emit(Event{Time: time.Now().UTC(), Step: step, Message: e.Redactor.Redact(ansiRe.ReplaceAllString(line, "")), Level: "output"})
}

// StripANSI removes terminal codes from s.
func StripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }
