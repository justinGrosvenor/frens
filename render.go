package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// ---- log / roster: human-facing rendering --------------------------------

func cmdLog(args []string) {
	_, fl := parse(args)
	mustFlags(fl, "tail", "run")
	r := loadRun(fl["run"])
	b, err := os.ReadFile(channelPath(r))
	if err != nil || len(b) == 0 {
		fmt.Println("(channel empty)")
		return
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if t := fl["tail"]; t != "" {
		n, err := strconv.Atoi(t)
		if err != nil || n < 1 {
			die("--tail wants a positive integer (got %q)", t)
		}
		if n < len(lines) {
			lines = lines[len(lines)-n:]
		}
	}
	fmt.Println(strings.Join(lines, "\n"))
}

func cmdRoster(args []string) {
	_, fl := parse(args)
	mustFlags(fl, "run")
	r := loadRun(fl["run"])
	fmt.Printf("run:  %s\ngoal: %s\ntab:  %s  channel:%s  hub:%s  lead:%s\n",
		r.Run, r.Goal, r.Window, r.ChannelBlock, r.HubBlock, r.LeadBlock)
	m := loadRoster(r)
	if len(m) == 0 {
		fmt.Println("(no teammates yet)")
		return
	}
	fmt.Printf("  %-12s %-7s %-8s %s\n", "ROLE", "HARNESS", "STATUS", "PANE")
	for _, x := range m {
		fmt.Printf("  %-12s %-7s %-8s %s\n     slice: %s\n", x.Role, x.Harness, x.Status, x.Block, oneline(x.Slice))
	}
}

// ---- team console (dev-console builds this out) ---------------------------

// cmdChannel renders the run's channel with a per-line ANSI formatter and
// stable per-agent colour. For now it falls through to the plain log; the
// console slice replaces this body (see README backlog).
func cmdChannel(args []string) {
	cmdLog(args)
}

// roleColor maps a role to a stable ANSI colour code so each agent keeps one
// colour across the whole run. dev-console grows the palette/formatter around it.
func roleColor(role string) int {
	h := 0
	for _, c := range role {
		h = h*31 + int(c)
	}
	if h < 0 {
		h = -h
	}
	palette := []int{31, 32, 33, 34, 35, 36, 91, 92, 93, 94, 95, 96}
	return palette[h%len(palette)]
}
