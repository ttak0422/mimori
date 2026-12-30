// Package application binds the model's operation catalogue to the same
// services as the CLI. It never interprets argv or accepts a caller identity.
package application

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/flow"
	"github.com/ttak0422/mimori/v2/internal/journal"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
)

type mode int

const (
	read    mode = iota
	inspect      // the user must also confirm a read outside the current conversation
	write
)

type empty struct{}
type byID struct{ ID string }
type revision struct {
	ID  string
	Rev int64
}
type call = rt.Caller
type operation = rt.Operation

// The concrete type is retained by the closure. No second interpretation of
// model-supplied JSON can change the request after approval.
func bind[A any, T any](name, description, arguments string, access mode, invoke func(context.Context, call, A) (T, error)) operation {
	return operation{Name: name, Description: description, Arguments: arguments, ReadOnly: access != write, Confirm: access != read, Bind: func(data json.RawMessage) (any, func(context.Context, call) (any, error), error) {
		var v A
		if err := journal.Decode(data, &v); err != nil {
			return nil, nil, fmt.Errorf("%s arguments: %w", name, err)
		}
		return v, func(ctx context.Context, c call) (any, error) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return invoke(ctx, c, v)
		}, nil
	}}
}

type service struct {
	wake   func(context.Context, string) (flow.ServiceStatus, error)
	thread func(rt.Request) (rt.Response, error)
}

func Operations() rt.Application {
	return service{wake: flow.Ensure, thread: rt.Call}.operations()
}
func (s service) operations() rt.Application {
	ops := s.threads()
	ops = append(ops, s.links()...)
	ops = append(ops, s.workflows()...)
	ops = append(ops, s.schedules()...)
	ops = append(ops, s.remotes()...)
	ops = append(ops, integrations()...)
	slices.SortFunc(ops, func(a, b operation) int { return strings.Compare(a.Name, b.Name) })
	return ops
}
func inFlow[A any, T any](s service, name, description, arguments string, access mode, fn func(context.Context, *flow.Engine, call, A) (T, error)) operation {
	return bind(name, description, arguments, access, func(ctx context.Context, c call, v A) (T, error) {
		var zero T
		e, err := flow.Open(c.Root, access == write)
		if err != nil {
			return zero, err
		}
		defer e.Close()
		e.Call = s.thread
		reply, err := fn(ctx, e, c, v)
		if err == nil && access == write {
			if _, err = s.wake(ctx, c.Root); err != nil {
				return zero, fmt.Errorf("request accepted. Inspect state before retrying. Coordinator wake failed: %w", err)
			}
		}
		return reply, err
	})
}
