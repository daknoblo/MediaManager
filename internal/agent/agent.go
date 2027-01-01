// Package agent offers MediaManager to programs. Every operation is defined once with
// the permission it needs; the HTTP interface and the MCP server only translate. What
// may have an effect is not decided here but in internal/fileops, and nothing here
// changes settings, accounts, modules or tokens.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/daknoblo/MediaManager/internal/acquisition"
	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/chain"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/disk"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/fileops"
	"github.com/daknoblo/MediaManager/internal/inventory"
	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/planning"
	"github.com/daknoblo/MediaManager/internal/scheduler"
	"github.com/daknoblo/MediaManager/internal/sorting"
	"github.com/daknoblo/MediaManager/internal/titles"
	"github.com/daknoblo/MediaManager/internal/wishes"
)

// Levels of access besides the permissions.
const (
	Approved domain.Permission = "approved" // any token of an approved account
	Personal domain.Permission = "personal" // the token was allowed to use personal data
)

// CallTimeout stays below the 45 seconds a gateway in front usually waits for an
// answer. Whatever can take longer returns a task.
const CallTimeout = 40 * time.Second

// Services are the parts of the application programs can use.
type Services struct {
	Acquisition *acquisition.Service
	Files       *inventory.Service
	Sorting     *sorting.Service
	Changes     *fileops.Files
	Chain       *chain.Service
	Library     *library.Service
	Planning    *planning.Service
	Wishes      *wishes.Service
	Scheduler   *scheduler.Scheduler
	Config      *config.Manager
}

// Service runs operations for programs.
type Service struct {
	Services
	audit *audit.Log
	log   *slog.Logger
	most  int // bytes of an answer
	ops   []*Op
	named map[string]*Op
}

// DefaultMaxBytes is the size of the longest answer. It fits a context of a million
// tokens.
const DefaultMaxBytes = 4 << 20

// New builds the service. most limits the size of answers.
func New(s Services, trail *audit.Log, log *slog.Logger, most int) *Service {
	if most <= 0 {
		most = DefaultMaxBytes
	}
	a := &Service{Services: s, audit: trail, log: log, most: most, named: map[string]*Op{}}
	a.ops = a.operations()
	for _, op := range a.ops {
		a.named[op.Name] = op
	}
	return a
}

// Operations lists everything programs can do.
func (a *Service) Operations() []*Op { return a.ops }

// Op is one operation.
type Op struct {
	Name        string // of the MCP tool
	Route       string // method and path of the HTTP interface
	Title       string
	Description string
	Access      domain.Permission
	Also        []domain.Permission // needed as well
	Writes      bool
	Destructive bool // can take something away
	Input       *jsonschema.Schema
	Output      *jsonschema.Schema
	run         func(ctx context.Context, actor domain.Actor, c *call, raw json.RawMessage) (any, error)
}

// call collects what the audit log records: kinds and numbers, never names.
type call struct {
	objectType, objectID string
	outcome, detail      string
}

func (c *call) about(kind string, id any) { c.objectType, c.objectID = kind, fmt.Sprint(id) }

// Error is a refusal a program can deal with. Its text never contains anything
// confidential.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Codes of errors.
const (
	CodeForbidden   = "forbidden"
	CodePersonal    = "personal_data_disabled"
	CodeInvalid     = "invalid_input"
	CodeNotFound    = "not_found"
	CodeConflict    = "conflict"
	CodeActive      = "already_active"
	CodeLoaded      = "already_loaded"
	CodeLimit       = "indexer_limit"
	CodeStale       = "search_too_old"
	CodeOutdated    = "out_of_date"
	CodeSetup       = "not_configured"
	CodeUnavailable = "service_unavailable"
	CodeUnchanged   = "not_carried_out"
	CodeBusy        = "busy"
	CodeInternal    = "internal"
)

func invalid(format string, args ...any) *Error {
	return &Error{CodeInvalid, fmt.Sprintf(format, args...)}
}

// define connects an operation with the function that carries it out.
func define[In, Out any](op Op, choices map[string][]any, run func(context.Context, domain.Actor, *call, In) (Out, error)) *Op {
	in, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("input of %s: %v", op.Name, err))
	}
	for name, values := range choices {
		p := in.Properties[name]
		if p == nil {
			panic(fmt.Sprintf("%s has no input %s", op.Name, name))
		}
		p.Enum = values
	}
	out, err := jsonschema.For[Out](nil)
	if err != nil {
		panic(fmt.Sprintf("output of %s: %v", op.Name, err))
	}
	resolved, err := in.Resolve(nil)
	if err != nil {
		panic(fmt.Sprintf("input of %s: %v", op.Name, err))
	}
	op.Input, op.Output = in, out
	op.run = func(ctx context.Context, actor domain.Actor, c *call, raw json.RawMessage) (any, error) {
		if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
			raw = json.RawMessage(`{}`)
		}
		var loose any
		var input In
		d := json.NewDecoder(bytes.NewReader(raw))
		if err := json.Unmarshal(raw, &loose); err != nil {
			return nil, invalid("the input is not JSON")
		}
		if err := resolved.Validate(loose); err != nil {
			return nil, invalid("%s", clean(err.Error()))
		}
		if err := d.Decode(&input); err != nil {
			return nil, invalid("the input does not fit the description of the operation")
		}
		if _, err := d.Token(); !errors.Is(err, io.EOF) {
			return nil, invalid("the input has more than one value")
		}
		return run(ctx, actor, c, input)
	}
	return &op
}

// clean shortens a message of the validation, which repeats the input.
func clean(text string) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	return string(r[:min(len(r), 300)])
}

func allowed(actor domain.Actor, access domain.Permission) *Error {
	if !actor.Approved() {
		return &Error{CodeForbidden, "the token gives no access"}
	}
	switch access {
	case Approved:
		return nil
	case Personal:
		if !actor.Member() {
			return &Error{CodePersonal, "this token may not use history, lists and suggestions of its owner; the owner can allow it when creating a token"}
		}
		return nil
	default:
		if !actor.Can(access) {
			return &Error{CodeForbidden, fmt.Sprintf("this needs the permission %q, which the token or its owner does not have", access)}
		}
		return nil
	}
}

// safely turns a mistake in an operation into an error: programs are answered outside of
// the server, where it would end the whole application.
func safely(op *Op, ctx context.Context, actor domain.Actor, c *call, raw json.RawMessage) (out any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("mistake in %s: %v\n%s", op.Name, r, debug.Stack())
		}
	}()
	return op.run(ctx, actor, c, raw)
}

// Call runs an operation. Whatever happens, it ends up in the audit log: each change
// and each refusal, and reading once in a while.
func (a *Service) Call(ctx context.Context, actor domain.Actor, name string, raw json.RawMessage) (any, *Error) {
	op := a.named[name]
	if op == nil {
		a.audit.Record(ctx, actor, audit.Event{Action: "agent.unknown", Outcome: audit.Rejected, Each: true})
		return nil, &Error{CodeNotFound, "there is no such operation"}
	}
	c := &call{}
	var out any
	failure := allowed(actor, op.Access)
	for _, p := range op.Also {
		if failure == nil {
			failure = allowed(actor, p)
		}
	}
	if failure == nil {
		release, err := a.Config.Gate().Enter()
		if err != nil {
			return nil, &Error{CodeBusy, "a reset is running, try again later"}
		}
		defer release()
		ctx, cancel := context.WithTimeout(ctx, CallTimeout)
		defer cancel()
		if out, err = safely(op, ctx, actor, c, raw); err != nil {
			failure = a.explain(op, err)
		}
	}
	e := audit.Event{Action: "agent." + op.Name, ObjectType: c.objectType, ObjectID: c.objectID, Outcome: audit.OK, Detail: c.detail, Routine: !op.Writes, Each: op.Writes || failure != nil}
	if len(e.ObjectID) > 100 {
		e.ObjectID = e.ObjectID[:100]
	}
	if c.outcome != "" {
		e.Outcome = c.outcome
	}
	if failure != nil {
		e.Outcome, e.Detail = audit.Rejected, failure.Code
		if failure.Code == CodeInternal || failure.Code == CodeUnavailable {
			e.Outcome = audit.Failed
		}
	}
	if !op.Writes {
		// Numbers of everything that was looked at would only fill the log.
		e.ObjectType, e.ObjectID = "", ""
	}
	a.audit.Record(ctx, actor, e)
	return out, failure
}

// explain translates errors of the services. Unknown ones go to the log only.
func (a *Service) explain(op *Op, err error) *Error {
	var known *Error
	switch {
	case errors.As(err, &known):
		return known
	case errors.Is(err, domain.ErrForbidden):
		return &Error{CodeForbidden, "not permitted"}
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, planning.ErrNotFound):
		return &Error{CodeNotFound, "there is nothing with this number"}
	case errors.Is(err, acquisition.ErrActive):
		return &Error{CodeActive, "a download for the same part of this title is already going on; see list_downloads"}
	case errors.Is(err, acquisition.ErrLoaded):
		return &Error{CodeLoaded, "exactly this release was loaded before; set again to load it once more"}
	case errors.Is(err, acquisition.ErrGrabs):
		return &Error{CodeLimit, "the indexer allows no more downloads for now"}
	case errors.Is(err, acquisition.ErrStale):
		return &Error{CodeStale, "search again before choosing"}
	case errors.Is(err, acquisition.ErrNotConfigured), errors.Is(err, planning.ErrNotConfigured):
		return &Error{CodeSetup, "a service this needs is not set up in MediaManager"}
	case errors.Is(err, acquisition.ErrOffline), errors.Is(err, library.ErrLookup):
		return &Error{CodeUnavailable, "a service this needs does not answer; try again later"}
	case errors.Is(err, acquisition.ErrUnchanged):
		return &Error{CodeUnchanged, "SABnzbd confirmed the change but did not carry it out"}
	case errors.Is(err, acquisition.ErrUnsure):
		return &Error{CodeConflict, "nothing proves that this release is the title; it only came up because of a search term. Ask a person, then call again with is_title"}
	case errors.Is(err, acquisition.ErrPerson):
		return &Error{CodeForbidden, "only a person can decide that, in MediaManager: it may load the same twice"}
	case errors.Is(err, sorting.ErrChanged), errors.Is(err, fileops.ErrStale):
		return &Error{CodeOutdated, "the files are different from what was shown, or the plan is too old; ask again before deciding"}
	case errors.Is(err, sorting.ErrLast):
		return &Error{CodeConflict, "one version has to stay that could be examined and is as long as the title"}
	case errors.Is(err, sorting.ErrMixed):
		return &Error{CodeConflict, "files of another title are in that directory; choose another title or directory"}
	case errors.Is(err, sorting.ErrMisplaced):
		return &Error{CodeConflict, "one of the files lies in the directory of another title than the one a person assigned it to, so nothing is deleted because of it; a person has to confirm the title or move the file"}
	case errors.Is(err, acquisition.ErrFiles), errors.Is(err, disk.ErrIO), errors.Is(err, disk.ErrTimeout), errors.Is(err, disk.ErrRoot):
		return &Error{CodeUnavailable, "the media drive does not answer; nothing happened, try again later"}
	case errors.Is(err, titles.ErrNotFound):
		return &Error{CodeNotFound, "TMDB does not know this title"}
	case errors.Is(err, acquisition.ErrState), errors.Is(err, inventory.ErrBusy), errors.Is(err, sorting.ErrBusy):
		return &Error{CodeConflict, "not possible in the current state"}
	case errors.Is(err, domain.ErrDuplicate):
		return &Error{CodeConflict, "it exists already"}
	case errors.Is(err, wishes.ErrOwned):
		return &Error{CodeConflict, "the library has it already"}
	case errors.Is(err, wishes.ErrListFull):
		return &Error{CodeConflict, "the list is full"}
	case errors.Is(err, inventory.ErrNumbers):
		return &Error{CodeInvalid, "a movie is a single file, and every file of a series needs an episode"}
	case errors.Is(err, acquisition.ErrInvalid), errors.Is(err, acquisition.ErrTerm), errors.Is(err, acquisition.ErrTermNumber), errors.Is(err, planning.ErrInvalid), errors.Is(err, inventory.ErrInvalid), errors.Is(err, sorting.ErrInvalid), errors.Is(err, fileops.ErrPlan):
		return &Error{CodeInvalid, "the values do not fit together"}
	case errors.Is(err, planning.ErrBusy), errors.Is(err, library.ErrBusy):
		return &Error{CodeBusy, "too many requests, try again shortly"}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return &Error{CodeUnavailable, "it took too long; try again later"}
	}
	a.log.Error("operation for a program failed", "operation", op.Name, "err", err)
	return &Error{CodeInternal, "internal error, see the log of MediaManager"}
}

// Listing selects a part of a list.
type Listing struct {
	Cursor string `json:"cursor,omitempty" jsonschema:"next_cursor of the previous answer, to continue a list"`
	Limit  int    `json:"limit,omitempty" jsonschema:"at most so many entries, 200 by default and 5000 at most"`
}

// Page says how much of a list an answer contains.
type Page struct {
	Total      int    `json:"total"`
	NextCursor string `json:"next_cursor,omitempty" jsonschema:"set if there is more"`
}

const (
	usualLimit = 200
	mostLimit  = 5000
)

// cut returns the wanted part of a list. An answer that would get too long ends
// earlier and says where to go on.
func cut[T any](a *Service, all []T, l Listing) ([]T, Page, error) {
	from := 0
	if l.Cursor != "" {
		n, err := strconv.Atoi(l.Cursor)
		if err != nil || n < 0 {
			return nil, Page{}, invalid("cursor has to be a next_cursor of an earlier answer")
		}
		from = min(n, len(all))
	}
	limit := l.Limit
	switch {
	case limit == 0:
		limit = usualLimit
	case limit < 0 || limit > mostLimit:
		return nil, Page{}, invalid("limit has to be between 1 and %d", mostLimit)
	}
	out := []T{}
	// Room for everything around the list.
	room := a.most - min(a.most/4, 16<<10)
	for _, v := range all[from:min(len(all), from+limit)] {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, Page{}, err
		}
		if room -= len(raw) + 1; room < 0 && len(out) > 0 {
			break
		}
		out = append(out, v)
	}
	page := Page{Total: len(all)}
	if next := from + len(out); next < len(all) {
		page.NextCursor = strconv.Itoa(next)
	}
	return out, page, nil
}
