package asl

import (
	"encoding/json"
	"fmt"
	"strings"
)

type StateType string

const (
	TypePass     StateType = "Pass"
	TypeTask     StateType = "Task"
	TypeChoice   StateType = "Choice"
	TypeWait     StateType = "Wait"
	TypeSucceed  StateType = "Succeed"
	TypeFail     StateType = "Fail"
	TypeParallel StateType = "Parallel"
	TypeMap      StateType = "Map"
)

type Machine struct {
	StartAt, Comment string
	States           map[string]State
	TimeoutSeconds   int
}

type State interface{ StateType() StateType }

type Path struct {
	Set, Null bool
	Value     string
}

func (p *Path) UnmarshalJSON(b []byte) error {
	p.Set = true
	if string(b) == "null" {
		p.Null = true
		return nil
	}
	return json.Unmarshal(b, &p.Value)
}

func (p Path) Or(def string) string {
	if !p.Set {
		return def
	}
	if p.Null {
		return ""
	}
	return p.Value
}

type Retrier struct {
	ErrorEquals     []string `json:"ErrorEquals"`
	IntervalSeconds int      `json:"IntervalSeconds"`
	MaxAttempts     *int     `json:"MaxAttempts"`
	BackoffRate     float64  `json:"BackoffRate"`
}

type Catcher struct {
	ErrorEquals []string `json:"ErrorEquals"`
	ResultPath  Path     `json:"ResultPath"`
	Next        string   `json:"Next"`
}

type IOFields struct {
	InputPath  Path   `json:"InputPath"`
	OutputPath Path   `json:"OutputPath"`
	Comment    string `json:"Comment"`
}

func (f IOFields) IO() IOFields { return f }

type Transition struct {
	Next string `json:"Next"`
	End  bool   `json:"End"`
}

type WorkFields struct {
	Transition
	IOFields
	Parameters     json.RawMessage `json:"Parameters"`
	ResultSelector json.RawMessage `json:"ResultSelector"`
	ResultPath     Path            `json:"ResultPath"`
	Retry          []Retrier       `json:"Retry"`
	Catch          []Catcher       `json:"Catch"`
}

type PassState struct {
	Transition
	IOFields
	Parameters json.RawMessage `json:"Parameters"`
	Result     json.RawMessage `json:"Result"`
	ResultPath Path            `json:"ResultPath"`
}

type TaskState struct {
	WorkFields
	Resource       string `json:"Resource"`
	TimeoutSeconds int    `json:"TimeoutSeconds"`
}

type ChoiceState struct {
	IOFields
	Choices []ChoiceRule `json:"Choices"`
	Default string       `json:"Default"`
}

type ChoiceRule struct {
	Variable                     string       `json:"Variable"`
	Next                         string       `json:"Next"`
	StringEquals                 *string      `json:"StringEquals"`
	StringLessThan               *string      `json:"StringLessThan"`
	StringGreaterThan            *string      `json:"StringGreaterThan"`
	StringLessThanEquals         *string      `json:"StringLessThanEquals"`
	StringGreaterThanEquals      *string      `json:"StringGreaterThanEquals"`
	StringEqualsPath             *string      `json:"StringEqualsPath"`
	StringLessThanPath           *string      `json:"StringLessThanPath"`
	StringGreaterThanPath        *string      `json:"StringGreaterThanPath"`
	StringLessThanEqualsPath     *string      `json:"StringLessThanEqualsPath"`
	StringGreaterThanEqualsPath  *string      `json:"StringGreaterThanEqualsPath"`
	NumericEquals                *float64     `json:"NumericEquals"`
	NumericLessThan              *float64     `json:"NumericLessThan"`
	NumericGreaterThan           *float64     `json:"NumericGreaterThan"`
	NumericLessThanEquals        *float64     `json:"NumericLessThanEquals"`
	NumericGreaterThanEquals     *float64     `json:"NumericGreaterThanEquals"`
	NumericEqualsPath            *string      `json:"NumericEqualsPath"`
	NumericLessThanPath          *string      `json:"NumericLessThanPath"`
	NumericGreaterThanPath       *string      `json:"NumericGreaterThanPath"`
	NumericLessThanEqualsPath    *string      `json:"NumericLessThanEqualsPath"`
	NumericGreaterThanEqualsPath *string      `json:"NumericGreaterThanEqualsPath"`
	BooleanEquals                *bool        `json:"BooleanEquals"`
	BooleanEqualsPath            *string      `json:"BooleanEqualsPath"`
	TimestampEquals              *string      `json:"TimestampEquals"`
	TimestampLessThan            *string      `json:"TimestampLessThan"`
	TimestampGreaterThan         *string      `json:"TimestampGreaterThan"`
	TimestampLessThanEquals      *string      `json:"TimestampLessThanEquals"`
	TimestampGreaterThanEquals   *string      `json:"TimestampGreaterThanEquals"`
	IsPresent                    *bool        `json:"IsPresent"`
	IsNull                       *bool        `json:"IsNull"`
	IsNumeric                    *bool        `json:"IsNumeric"`
	IsString                     *bool        `json:"IsString"`
	IsBoolean                    *bool        `json:"IsBoolean"`
	IsTimestamp                  *bool        `json:"IsTimestamp"`
	And                          []ChoiceRule `json:"And"`
	Or                           []ChoiceRule `json:"Or"`
	Not                          *ChoiceRule  `json:"Not"`
}

type WaitState struct {
	Transition
	IOFields
	Seconds       *int   `json:"Seconds"`
	Timestamp     string `json:"Timestamp"`
	SecondsPath   string `json:"SecondsPath"`
	TimestampPath string `json:"TimestampPath"`
}

type SucceedState struct{ IOFields }

type FailState struct {
	Error   string `json:"Error"`
	Cause   string `json:"Cause"`
	Comment string `json:"Comment"`
}

type ParallelState struct {
	WorkFields
	Branches []*Machine `json:"Branches"`
}

type MapState struct {
	WorkFields
	ItemsPath      string          `json:"ItemsPath"`
	ItemProcessor  *Machine        `json:"ItemProcessor"`
	Iterator       *Machine        `json:"Iterator"`
	MaxConcurrency int             `json:"MaxConcurrency"`
	ItemSelector   json.RawMessage `json:"ItemSelector"`
}

func (PassState) StateType() StateType     { return TypePass }
func (TaskState) StateType() StateType     { return TypeTask }
func (ChoiceState) StateType() StateType   { return TypeChoice }
func (WaitState) StateType() StateType     { return TypeWait }
func (SucceedState) StateType() StateType  { return TypeSucceed }
func (FailState) StateType() StateType     { return TypeFail }
func (ParallelState) StateType() StateType { return TypeParallel }
func (MapState) StateType() StateType      { return TypeMap }

func (m MapState) Processor() *Machine {
	if m.ItemProcessor != nil {
		return m.ItemProcessor
	}
	return m.Iterator
}

var stateDecoders = map[StateType]func(json.RawMessage) (State, error){
	TypePass: decodeState[PassState], TypeTask: decodeState[TaskState],
	TypeChoice: decodeState[ChoiceState], TypeWait: decodeState[WaitState],
	TypeSucceed: decodeState[SucceedState], TypeFail: decodeState[FailState],
	TypeParallel: decodeState[ParallelState], TypeMap: decodeState[MapState],
}

func decodeState[T State](b json.RawMessage) (State, error) {
	var s T
	return s, json.Unmarshal(b, &s)
}

func (m *Machine) UnmarshalJSON(b []byte) error {
	var raw struct {
		StartAt, Comment string
		States           map[string]json.RawMessage
		TimeoutSeconds   int
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	m.StartAt, m.TimeoutSeconds, m.Comment = raw.StartAt, raw.TimeoutSeconds, raw.Comment
	m.States = make(map[string]State, len(raw.States))
	for name, rawState := range raw.States {
		var head struct{ Type StateType }
		if err := json.Unmarshal(rawState, &head); err != nil {
			return fmt.Errorf("state %q: %w", name, err)
		}
		if head.Type == "" {
			return fmt.Errorf("state %q: missing Type", name)
		}
		dec, ok := stateDecoders[head.Type]
		if !ok {
			return fmt.Errorf("state %q: unknown state Type %q", name, head.Type)
		}
		st, err := dec(rawState)
		if err != nil {
			return fmt.Errorf("state %q: %w", name, err)
		}
		m.States[name] = st
	}
	return nil
}

type ParseError struct{ Path, Msg string }

func (e *ParseError) Error() string {
	if e.Path == "" {
		return e.Msg
	}
	return e.Path + ": " + e.Msg
}

func errAt(path, format string, args ...any) error {
	return &ParseError{Path: path, Msg: fmt.Sprintf(format, args...)}
}

func Parse(definition string) (*Machine, error) {
	if strings.TrimSpace(definition) == "" {
		return nil, errAt("", "definition is empty")
	}
	var m Machine
	if err := json.Unmarshal([]byte(definition), &m); err != nil {
		return nil, errAt("", "invalid JSON: %s", err)
	}
	if err := validateMachine(&m, ""); err != nil {
		return nil, err
	}
	return &m, nil
}

func validateMachine(m *Machine, prefix string) error {
	join := func(f string) string { return strings.TrimPrefix(prefix+"."+f, ".") }
	if m.StartAt == "" {
		return errAt(join("StartAt"), "StartAt is required")
	}
	if len(m.States) == 0 {
		return errAt(join("States"), "States must not be empty")
	}
	if err := checkState(m, join("StartAt"), "StartAt", m.StartAt, ""); err != nil {
		return err
	}
	for name, st := range m.States {
		if err := validateState(m, st, join("States."+name)); err != nil {
			return err
		}
	}
	return nil
}

func validateState(m *Machine, st State, path string) error {
	switch s := st.(type) {
	case PassState:
		return validateTransition(m, path, s.Transition)
	case TaskState:
		if strings.TrimSpace(s.Resource) == "" {
			return errAt(path, "Task state requires a Resource")
		}
		return validateWork(m, path, s.WorkFields)
	case WaitState:
		set := 0
		for _, ok := range [4]bool{s.Seconds != nil, s.Timestamp != "", s.SecondsPath != "", s.TimestampPath != ""} {
			if ok {
				set++
			}
		}
		if set != 1 {
			return errAt(path, "Wait state requires exactly one of Seconds, Timestamp, SecondsPath, TimestampPath")
		}
		return validateTransition(m, path, s.Transition)
	case ChoiceState:
		if len(s.Choices) == 0 {
			return errAt(path, "Choice state requires at least one rule")
		}
		for i, r := range s.Choices {
			rp := fmt.Sprintf("%s.Choices[%d]", path, i)
			if err := checkState(m, rp, "Next", r.Next, "Choice rule requires Next"); err != nil {
				return err
			}
			if len(r.And) == 0 && len(r.Or) == 0 && r.Not == nil && strings.TrimSpace(r.Variable) == "" {
				return errAt(rp, "Choice rule has no condition")
			}
		}
		if s.Default != "" {
			return checkState(m, path, "Default", s.Default, "")
		}
		return nil
	case SucceedState, FailState:
		return nil
	case ParallelState:
		if len(s.Branches) == 0 {
			return errAt(path, "Parallel state requires at least one branch")
		}
		for i, b := range s.Branches {
			if err := validateMachine(b, fmt.Sprintf("%s.Branches[%d]", path, i)); err != nil {
				return err
			}
		}
		return validateWork(m, path, s.WorkFields)
	case MapState:
		if proc := s.Processor(); proc == nil {
			return errAt(path, "Map state requires an ItemProcessor")
		} else if err := validateMachine(proc, path+".ItemProcessor"); err != nil {
			return err
		}
		return validateWork(m, path, s.WorkFields)
	default:
		return errAt(path, "unsupported state type")
	}
}

func validateWork(m *Machine, path string, w WorkFields) error {
	if err := validateTransition(m, path, w.Transition); err != nil {
		return err
	}
	for i, c := range w.Catch {
		if err := checkState(m, fmt.Sprintf("%s.Catch[%d]", path, i), "Next", c.Next, "Catch requires Next"); err != nil {
			return err
		}
	}
	return nil
}

func validateTransition(m *Machine, path string, t Transition) error {
	if t.End {
		if t.Next != "" {
			return errAt(path, "state must not set both Next and End")
		}
		return nil
	}
	return checkState(m, path, "Next", t.Next, "non-terminal state must set Next or End")
}

func checkState(m *Machine, path, field, target, emptyMsg string) error {
	if target == "" {
		return errAt(path, "%s", emptyMsg)
	}
	if _, ok := m.States[target]; !ok {
		return errAt(path, "%s %q is not a defined state", field, target)
	}
	return nil
}
