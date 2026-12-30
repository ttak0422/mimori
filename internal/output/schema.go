// Package output validates structured results without resolving external
// files or remote schema URLs. Retain the original JSON number precision.
package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	js "github.com/santhosh-tekuri/jsonschema/v6"
)

type localOnly struct{}

func (localOnly) Load(string) (any, error) {
	return nil, errors.New("external schema references are disabled")
}
func Compile(data []byte) (*js.Schema, error) {
	if len(data) == 0 || len(data) > 32768 || !json.Valid(data) {
		return nil, errors.New("expected a JSON Schema up to 32 KiB")
	}
	doc, err := js.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	c := js.NewCompiler()
	c.UseLoader(localOnly{})
	// Use a hierarchical base so a relative $ref resolves to a distinct
	// resource and must pass through localOnly, never back to this schema.
	const key = "https://mimori.invalid/output.json"
	if err = c.AddResource(key, doc); err != nil {
		return nil, err
	}
	schema, err := c.Compile(key)
	if err != nil {
		return nil, fmt.Errorf("invalid output schema: %w", err)
	}
	return schema, nil
}
func Validate(schema *js.Schema, data []byte) error {
	if schema == nil || len(data) == 0 || len(data) > 65536 || !json.Valid(data) {
		return errors.New("expected one JSON result up to 64 KiB")
	}
	doc, err := js.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return err
	}
	if err = schema.Validate(doc); err != nil {
		msg := strings.ToValidUTF8(err.Error(), "?")
		return fmt.Errorf("output does not match schema: %.1024s", msg)
	}
	return nil
}
