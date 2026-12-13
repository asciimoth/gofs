package gofs

import (
	"encoding/json"
	"fmt"
)

// MarshalJSON produces a diagnostic record. It omits absent operands, uses
// canonical ASCII for paths and retains the numeric Effect. Code and Err
// are diagnostic text. Use [Classify] on the original error for decisions.
func (e OpError) MarshalJSON() ([]byte, error) {
	record := struct {
		Op        string `json:",omitempty"`
		Stage     string `json:",omitempty"`
		Path      *Path  `json:",omitempty"`
		NewPath   *Path  `json:",omitempty"`
		Component *Path  `json:",omitempty"`
		Code      string `json:",omitempty"`
		Effect    Effect
		Err       string `json:",omitempty"`
	}{Op: e.Op, Stage: e.Stage, Effect: e.Effect}
	if e.Path.IsValid() {
		record.Path = &e.Path
	}
	if e.NewPath.IsValid() {
		record.NewPath = &e.NewPath
	}
	if e.Component.IsValid() {
		record.Component = &e.Component
	}
	if e.Code != nil {
		record.Code = fmt.Sprint(e.Code)
	}
	if e.Err != nil {
		record.Err = fmt.Sprint(e.Err)
	}
	return json.Marshal(record)
}
