package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"syscall"

	"github.com/Shougo/goda.vim/host"
	"github.com/Shougo/goda.vim/sdk"
	rt "github.com/ttak0422/mimori/v2/internal/runtime"
	"github.com/ttak0422/mimori/v2/internal/work"
)

type plugin struct{}

func (plugin) Name() string { return "mimori" }
func (plugin) Handlers() map[string]sdk.Handler {
	return map[string]sdk.Handler{"request": request, "list": listWork}
}

// Work is shared by all profiles at this root. Do not start a daemon or
// look up a harness to display a snapshot.
func listWork(ctx context.Context, h sdk.Host, args []any) (any, error) {
	var dir, project, ticket string
	if err := sdk.DecodeArgs(args, &dir, &project, &ticket); err != nil {
		return nil, err
	}
	items, err := work.List(ctx, dir, project, 20)
	if err != nil {
		return nil, h.Notify(ctx, "MimoriWorkResult", ticket, []work.Work{}, err.Error())
	}
	return nil, h.Notify(ctx, "MimoriWorkResult", ticket, items, "")
}

func request(ctx context.Context, h sdk.Host, args []any) (any, error) {
	var ticket, raw string
	if err := sdk.DecodeArgs(args, &ticket, &raw); err != nil {
		return nil, err
	}
	var q rt.Request
	var r rt.Response
	err := json.Unmarshal([]byte(raw), &q)
	if err == nil {
		r, err = rt.Call(q)
	}
	if err != nil {
		r.Error = err.Error()
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return nil, h.Notify(ctx, "MimoriResult", ticket, string(b))
}

func main() {
	syscall.Umask(0077)
	if len(os.Args) == 4 && os.Args[1] == "serve" {
		if err := rt.Serve(os.Args[2], os.Args[3]); err != nil {
			log.Fatal(err)
		}
		return
	}
	host.Main(plugin{})
}
