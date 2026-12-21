// Package trace records what ward did, step by step, with real timings.
package trace

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"time"
)

// Step is one operation ward performed, with how long it took.
type Step struct {
	Index  int    `json:"i"`
	Phase  string `json:"phase"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
	Micros int64  `json:"us"`
	OK     bool   `json:"ok"`
	Note   string `json:"note,omitempty"`
}

// Trace is the full record of one ward run.
type Trace struct {
	WardVersion string    `json:"ward_version"`
	Kernel      string    `json:"kernel"`
	Arch        string    `json:"arch"`
	HostUID     int       `json:"host_uid"`
	HostPID     int       `json:"host_pid"`
	Rootfs      string    `json:"rootfs"`
	Command     []string  `json:"command"`
	Steps       []Step    `json:"steps"`
	Started     time.Time `json:"started"`
	TotalMicros int64     `json:"total_us"`
}

// Recorder accumulates steps.
type Recorder struct {
	t     Trace
	start time.Time
}

// New starts a recorder for one run.
func New(version, kernel, arch string, hostUID, hostPID int, rootfs string, command []string) *Recorder {
	now := time.Now()
	return &Recorder{
		t: Trace{
			WardVersion: version,
			Kernel:      kernel,
			Arch:        arch,
			HostUID:     hostUID,
			HostPID:     hostPID,
			Rootfs:      rootfs,
			Command:     command,
			Started:     now.UTC(),
		},
		start: now,
	}
}

// Do runs fn and records it as a step. It returns fn's error unchanged.
func (r *Recorder) Do(phase, name, detail string, fn func() error) error {
	began := time.Now()
	err := fn()
	step := Step{
		Index:  len(r.t.Steps),
		Phase:  phase,
		Name:   name,
		Detail: detail,
		Micros: time.Since(began).Microseconds(),
		OK:     err == nil,
	}
	if err != nil {
		step.Note = err.Error()
	}
	r.t.Steps = append(r.t.Steps, step)
	return err
}

// Note records a step that did no work (a skip, or a fact learned).
func (r *Recorder) Note(phase, name, detail, note string) {
	r.t.Steps = append(r.t.Steps, Step{
		Index: len(r.t.Steps), Phase: phase, Name: name, Detail: detail, OK: true, Note: note,
	})
}

// Trace finishes and returns the record.
func (r *Recorder) Trace() Trace {
	out := r.t
	out.TotalMicros = time.Since(r.start).Microseconds()
	sort.SliceStable(out.Steps, func(i, j int) bool { return out.Steps[i].Index < out.Steps[j].Index })
	return out
}

// Write saves the trace as indented JSON.
func Write(path string, t Trace) error {
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644)
}

// ReadStream loads a trace from a reader, such as the pipe a container writes
// its trace to.
func ReadStream(r io.Reader) (Trace, error) {
	var t Trace
	b, err := io.ReadAll(r)
	if err != nil {
		return t, err
	}
	if len(b) == 0 {
		return t, errors.New("no trace written")
	}
	err = json.Unmarshal(b, &t)
	return t, err
}

// Read loads a trace from disk.
func Read(path string) (Trace, error) {
	var t Trace
	b, err := os.ReadFile(path)
	if err != nil {
		return t, err
	}
	err = json.Unmarshal(b, &t)
	return t, err
}
