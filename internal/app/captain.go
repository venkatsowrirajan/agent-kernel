package app

import (
	"context"
	"encoding/json"
	"fmt"
)

// CaptainExtension is an app's part of the captain MCP server: the tools it
// adds next to the kernel's own (docs/design/kernel-app-split.md, phase 2).
// The kernel refuses to start the server when an app tool takes a name
// already in use. Apps add nothing to the server's instructions, which the
// kernel's text and the user's notes already fill, so a tool's description
// says when to call it.
type CaptainExtension struct {
	App   string // the app's name, for errors
	Tools []CaptainTool
}

// CaptainTool is one tool an app adds to the captain.
type CaptainTool struct {
	Name        string
	Description string
	// Input is the tool's input JSON Schema, which must be an object
	// schema. Nil takes an object with any properties.
	Input json.RawMessage
	// ReadOnly says the tool changes nothing, and Destructive that it may
	// delete the user's work. A tool with neither changes state but deletes
	// nothing.
	ReadOnly, Destructive bool
	// Call runs the tool on the caller's JSON arguments. Its text is the
	// tool's result, and an error comes back to the captain as a tool error.
	Call func(ctx context.Context, args json.RawMessage) (string, error)
}

// Check says what is wrong with the tool's definition, if anything.
func (t CaptainTool) Check() error {
	switch {
	case t.Name == "":
		return fmt.Errorf("a captain tool has no name")
	case t.Call == nil:
		return fmt.Errorf("captain tool %s has no Call", t.Name)
	case t.ReadOnly && t.Destructive:
		return fmt.Errorf("captain tool %s is both read-only and destructive", t.Name)
	case t.Input == nil:
		return nil
	}
	var s struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(t.Input, &s); err != nil {
		return fmt.Errorf("captain tool %s: input schema: %w", t.Name, err)
	}
	if s.Type != "object" {
		return fmt.Errorf("captain tool %s: input schema has type %q, not \"object\"", t.Name, s.Type)
	}
	return nil
}
