// Package harness is the one contract between nocx-server and an agent it runs.
//
// ADR-anntnxdj decision 1: every agent is an implementation of this contract,
// and the core knows nothing else. A connector supplies what its agent's own
// interface requires; this package supplies what every connector needs — the
// process and its pipes, the turn's lifetime, and the event vocabulary the
// product reads. Nothing outside a connector names an agent.
//
// One process serves a conversation's sequential turns. The session actor owns
// protocol I/O and lifecycle. The agent's terminal ends a turn; process death
// fails it. Wait derives from exactly the terminal published on Events.
package harness

import (
	"context"
	"errors"
)

// Harness runs one agent. It is the whole of what the core and the renderer
// see; a connector implements it for one agent family.
type Harness interface {
	ConnectorFacts
	// Readiness reports whether this agent can run a turn now, and what to
	// tell a person when it cannot.
	Readiness(ctx context.Context) Readiness
	// Run starts one turn. Cancelling ctx ends the turn just as Cancel does.
	// The returned Turn belongs to the conversation session.
	Run(ctx context.Context, spec TurnSpec) (Turn, error)
}

// Turn is one question and its ordered event stream.
type Turn interface {
	// Events is the turn's stream. It is ordered, closes exactly once, and
	// carries one terminal event (an end or a failure) before it closes. The
	// channel must be drained for lossless delivery. Cancellation still ends
	// the turn when a disconnected consumer stops reading; queued deltas may
	// be discarded to make room for the terminal failure.
	Events() <-chan Event
	// Cancel stops the turn and everything it started. It is safe to call
	// after the turn ended.
	Cancel(ctx context.Context) error
	// Wait returns the published terminal's model/usage or failure. It does not
	// wait for session exit. Its context cancels only this observer. A cancel
	// taken before the agent terminal wins; later cancellation cannot rewrite it.
	Wait(ctx context.Context) (Outcome, error)
}

// Steerer is an optional capability: an agent that accepts a person's message
// while a turn is running. Asked of a connector, never inferred from its name.
type Steerer interface {
	Steer(ctx context.Context, text string) error
}

// SteerHandback is the capability a turn has after it was cancelled: it says
// which of the person's messages the agent had queued and dropped with the
// turn. Those are precisely the ones nobody used, so they are the ones the
// caller asks as the conversation's next questions — a message pi had already
// delivered is not handed back, because asking it again would run it twice
// (ADR-4khgzeyp decision 3).
//
// It is read AFTER Wait returns; before that the turn has not finished dropping
// anything.
type SteerHandback interface {
	DroppedSteers() []string
}

// ModelReadiness checks a specific chosen model instead of the native default.
type ModelReadiness interface {
	ReadinessForModel(ctx context.Context, model string) Readiness
}

// ErrModelNotOffered distinguishes a removed explicit selection from an
// unavailable connector or credentials.
var ErrModelNotOffered = errors.New("the selected model is not in the agent's catalogue")

// ModelCheck validates a selection and reports readiness from the same
// catalogue snapshot. A connector can refresh discovery on an explicit miss.
type ModelCheck interface {
	CheckModel(ctx context.Context, model string) (Readiness, error)
}

// ModelAuthInvalidator forces the next check for a newly selected model to
// read credentials again.
type ModelAuthInvalidator interface {
	InvalidateModelAuth(model string)
}

// Cataloguer is an optional capability: the models an agent can run, for the
// role picker. A connector without it runs on the agent's own default.
type Cataloguer interface {
	Models(ctx context.Context) ([]Model, error)
}

// CatalogueSnapshot is one agent's readiness and models taken together: the two
// answers a catalogue row needs, read from ONE observation of the agent.
type CatalogueSnapshot struct {
	Readiness Readiness
	Models    []Model
}

// Snapshotter is the optional capability of answering a catalogue row in one
// observation. Readiness and Models are two questions about the same state, and
// asking them separately is a second read of the agent: it can launch it twice
// per pass, answer the list from one run and the verdict from another, and let
// the second run's failure remove a row the first had already answered
// (ALX-2623). A connector that can read both at once says so here.
type Snapshotter interface {
	Snapshot(ctx context.Context) CatalogueSnapshot
}

// ConnectorFacts states facts the product must show independently of optional
// operations. Harness requires these facts for every supported connector.
type ConnectorFacts interface {
	Facts() Facts
}

// ToolBoundary states whether built-in tools are disabled or merely discouraged.
type ToolBoundary string

const (
	NocxToolsOnly          ToolBoundary = "nocx_tools_only"
	NocxToolsByInstruction ToolBoundary = "nocx_tools_by_instruction"
)

// Steering states what a connector does with a person's message sent while a
// turn runs. It is a FACT the connector states, never a capability guessed from
// an error at call time: the block draws the message differently for each, and
// the core decides whether to hand the message to the agent or keep it for the
// next question (ADR-anntnxdj decision 4).
type Steering string

const (
	// Steers means the message reaches the agent inside the running turn,
	// before its next model call.
	Steers Steering = "steers"
	// QueuesNextQuestion means the agent cannot take it while it answers, and
	// the message is kept and asked as the conversation's next question once
	// the current turn ends.
	QueuesNextQuestion Steering = "queues_next_question"
)

// Facts describes guarantees, not a guess based on the agent's name. A connector
// unable to report the answering model cannot promise to pin it across turns.
type Facts struct {
	ToolBoundary              ToolBoundary
	ContinuesConversationByID bool
	ReportsAnsweringModel     bool
	// Steering is what happens to a message a person sends while a turn runs.
	// Every supported connector states one of the two.
	Steering Steering
}

// EventKind names one kind of event in a turn's ordered stream. The set is
// closed: a new kind is a contract change, because the block draws each one
// differently.
type EventKind string

const (
	// EventAnswerDelta is a chunk of the answer — the model's own prose, and
	// the only thing that is the answer.
	EventAnswerDelta EventKind = "answer_delta"
	// EventReasoningDelta is a chunk of the model's thinking. Its own kind
	// because an answer that concatenates thinking with prose is not the
	// answer.
	EventReasoningDelta EventKind = "reasoning_delta"
	// EventToolStarted is a tool call the agent is about to make.
	EventToolStarted EventKind = "tool_started"
	// EventToolFinished is that call's completion. The result itself belongs
	// to the tool endpoint's record, not to this stream.
	EventToolFinished EventKind = "tool_finished"
	// EventEnd is the agent's own end of a successful turn, with the model
	// that answered and its usage when the agent states one.
	EventEnd EventKind = "end"
	// EventFailure is a turn that failed, with the reason a person can read.
	EventFailure EventKind = "failure"
)

// Event is one event of a turn's ordered stream.
type Event struct {
	Kind EventKind
	// Text is the delta, for EventAnswerDelta and EventReasoningDelta.
	Text string
	// Tool is the call, for EventToolStarted and EventToolFinished.
	Tool *ToolCall
	// Outcome carries model and accumulated usage for every terminal, including failure and cancellation.
	Outcome *Outcome
	// Failure is the reason, for EventFailure.
	Failure *Failure
}

// ToolCall identifies one tool call by the name the agent used and the id the
// model gave it. The id is what lets a started call and its finish be one
// thing on screen.
type ToolCall struct {
	Name string
	ID   string
	// AgentCallKey is the connector's correlation key when its RPC start
	// carries the same private metadata as the tool endpoint invocation.
	AgentCallKey string
}

// Usage is what an agent states about one turn's model calls.
type Usage struct {
	InputTokens      int
	OutputTokens     int
	CacheReadTokens  int
	CacheWriteTokens int
}

// Failure is a turn that did not succeed, as the agent stated it or as the
// shared base concluded from the process.
type Failure struct {
	Reason string
}

// ReadinessState is the closed set a person's Settings sees for one agent.
type ReadinessState string

const (
	// NotInstalled means the agent program was not found.
	NotInstalled ReadinessState = "not_installed"
	// NotConfigured means the agent is installed but cannot run a turn yet —
	// for pi, no provider is configured.
	NotConfigured ReadinessState = "not_configured"
	// Ready means a turn can run now.
	Ready ReadinessState = "ready"
)

// Readiness is whether an agent can run a turn, and the sentence a person
// needs to fix it when it cannot.
type Readiness struct {
	State   ReadinessState
	Message string
}

// Model is one model an agent can run, as its catalogue names it.
type Model struct {
	ID   string
	Name string
}

// Outcome is what the agent states about a turn, even when it fails or is cancelled.
type Outcome struct {
	// Model is the model that actually answered. It is what the block names,
	// and what a conversation pins.
	Model string
	// Usage is what the agent reported, or nil when it reported none. nil is
	// not zero: an agent that says nothing about usage shows nothing rather
	// than a made-up zero.
	Usage *Usage
}

// TurnSpec is one turn's input. Everything that belongs to one turn lives
// here; nocx's system prompt does not, because it is the same bytes on every
// turn and the cache prefix depends on that.
type TurnSpec struct {
	// ModelSelected records the resolved model before the first answer is published.
	// A turn that produces no answer leaves the conversation unpinned.
	ModelSelected func(context.Context, string) error

	// ConversationID names the conversation whose agent session this turn
	// continues.
	ConversationID string
	// Text is the person's message.
	Text string
	// Model is the chosen model, or empty for the agent's own default.
	Model string
	// SystemPrompt is nocx's system prompt, with the person's own
	// instructions already in it. A connector appends it to the agent's own
	// prompt rather than replacing it.
	SystemPrompt string
	// Dir is the working directory the agent runs in.
	Dir string
	// Tools is how this turn's tools reach the agent.
	Tools ToolBridge
	// Authority is the assistant kernel for this turn, never a previous turn.
	Authority TurnAuthority
}

// ToolBridge is the turn's one way to nocx's tools: the argv the agent's MCP
// server entry launches, and the variables added to THAT child's environment
// only. The bearer lives in Env; the agent itself must never see it.
type ToolBridge struct {
	Command []string
	Env     []string
}
