package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/justinGrosvenor/frens/link"
)

// cmdOstra is the frens-native tool for an external agent control plane. It resolves
// a plane from the environment (OSTRA_CORE_URL / OSTRA_TOKEN) and runs one verb
// against the generic link surface, so the command never depends on a provider.
//
// With no OSTRA_CORE_URL configured it binds the null adapter: every verb prints a
// "no control plane linked" hint, so the command is safe and honest on a standalone
// frens. The ostra adapter (M1) plugs in behind link.Select with no change here.
// See ~/frens-notes/ostra-integration-plan.md.
//
//	frens ostra tasks                     list in-flight tasks
//	frens ostra watch                     stream fleet events (M1: into the hub)
//	frens ostra steer <task> <message...> nudge a drifting task
//	frens ostra takeover <task>           claim the driver seat
//	frens ostra mem get <key>             read the shared brain
//	frens ostra mem search <query...>     search the shared brain
//	frens ostra mem put <key> <value...>  write, with provenance (gated at M4)
func cmdOstra(args []string) {
	if len(args) == 0 || hasHelpFlag(args) {
		fmt.Printf("usage: %s\n", usage["ostra"])
		return
	}
	verb, rest := args[0], args[1:]

	cp, err := link.Select(link.FromEnv())
	if err != nil {
		die("ostra link: %v", err)
	}
	ctx := context.Background()

	switch verb {
	case "tasks":
		ostraTasks(ctx, cp)
	case "watch":
		ostraWatch(ctx, cp)
	case "steer":
		ostraSteer(ctx, cp, rest)
	case "takeover":
		ostraTakeover(ctx, cp, rest)
	case "mem":
		ostraMem(ctx, cp, rest)
	default:
		die("unknown `frens ostra` verb %q (tasks|watch|steer|takeover|mem)", verb)
	}
}

func ostraTasks(ctx context.Context, cp link.ControlPlane) {
	tasks, err := cp.Fleet().List(ctx)
	if err != nil {
		reportLinkErr("list tasks", err)
		return
	}
	if len(tasks) == 0 {
		fmt.Println("no in-flight tasks")
		return
	}
	for _, t := range tasks {
		driver := t.Driver
		if driver == "" {
			driver = "-"
		}
		fmt.Printf("%-12s %-10s %-10s %s\n", t.ID, t.Status, driver, t.Title)
	}
}

func ostraWatch(ctx context.Context, cp link.ControlPlane) {
	events, err := cp.Fleet().Watch(ctx)
	if err != nil {
		reportLinkErr("watch fleet", err)
		return
	}
	// M1 renders these into this run's hub (channel.log + roster) via push(); until
	// a real plane is linked this loop simply drains to stdout. A control-plane
	// source token must satisfy validToken (e.g. "ostra_task_42"), since the hub's
	// say-frames reject anything else.
	for ev := range events {
		fmt.Printf("[%s] %s %s: %s\n", ev.Kind, ev.TaskID, ev.Status, oneline(ev.Summary))
	}
}

func ostraSteer(ctx context.Context, cp link.ControlPlane, rest []string) {
	if len(rest) < 2 {
		die("usage: frens ostra steer <task> <message...>")
	}
	task := rest[0]
	msg := strings.TrimSpace(strings.Join(rest[1:], " "))
	if msg == "" {
		die("steer message is empty")
	}
	if err := cp.Fleet().Steer(ctx, task, msg); err != nil {
		reportLinkErr("steer "+task, err)
		return
	}
	fmt.Printf("steered %s\n", task)
}

func ostraTakeover(ctx context.Context, cp link.ControlPlane, rest []string) {
	if len(rest) < 1 {
		die("usage: frens ostra takeover <task>")
	}
	task := rest[0]
	who := link.Identity{Tool: "frens", Role: leadRole()}
	if err := cp.Fleet().Takeover(ctx, task, who); err != nil {
		reportLinkErr("take over "+task, err)
		return
	}
	fmt.Printf("%s/%s took over %s\n", who.Tool, who.Role, task)
}

func ostraMem(ctx context.Context, cp link.ControlPlane, rest []string) {
	if len(rest) == 0 {
		die("usage: frens ostra mem <get|search|put> ...")
	}
	sub, rest := rest[0], rest[1:]
	mem := cp.Memory()
	switch sub {
	case "get":
		if len(rest) < 1 {
			die("usage: frens ostra mem get <key>")
		}
		e, ok, err := mem.Get(ctx, rest[0])
		if err != nil {
			reportLinkErr("mem get", err)
			return
		}
		if !ok {
			fmt.Printf("no entry for %q\n", rest[0])
			return
		}
		fmt.Printf("%s = %s  (from %s/%s)\n", e.Key, e.Value, e.Origin, e.Author)
	case "search":
		if len(rest) < 1 {
			die("usage: frens ostra mem search <query...>")
		}
		entries, err := mem.Search(ctx, strings.Join(rest, " "))
		if err != nil {
			reportLinkErr("mem search", err)
			return
		}
		if len(entries) == 0 {
			fmt.Println("no matching entries")
			return
		}
		for _, e := range entries {
			fmt.Printf("%-24s %s  (from %s/%s)\n", e.Key, oneline(e.Value), e.Origin, e.Author)
		}
	case "put":
		if len(rest) < 2 {
			die("usage: frens ostra mem put <key> <value...>")
		}
		e := link.Entry{
			Key:        rest[0],
			Value:      strings.TrimSpace(strings.Join(rest[1:], " ")),
			Origin:     "frens",
			Author:     leadRole(),
			Provenance: "frens ostra mem put",
		}
		if err := mem.Put(ctx, e); err != nil {
			reportLinkErr("mem put", err)
			return
		}
		fmt.Printf("wrote %s\n", e.Key)
	default:
		die("unknown `frens ostra mem` verb %q (get|search|put)", sub)
	}
}

// leadRole names who the frens side is acting as across the link.
func leadRole() string {
	if me := env("FRENS_ME"); me != "" {
		return me
	}
	return "lead"
}

// reportLinkErr turns a not-linked error into a helpful hint and dies on anything
// else, so a standalone frens reads as "nothing linked" rather than a failure.
func reportLinkErr(what string, err error) {
	if errors.Is(err, link.ErrNotLinked) {
		fmt.Printf("%s: no control plane linked (set %s to link one; the ostra adapter lands in M1)\n",
			what, link.EnvCoreURL)
		return
	}
	if errors.Is(err, link.ErrNoFleet) {
		fmt.Printf("%s: %v\n", what, err)
		return
	}
	die("%s: %v", what, err)
}
