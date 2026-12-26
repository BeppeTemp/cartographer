package main

// `doctor` with several servers: each server is checked through its own view,
// and a finding says which one it is about. With one server there is one entry
// with no label, so its findings are the ones of a single-server client.

import (
	"errors"
	"io"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/service"
)

// doctorServer is one server as doctor probed it.
type doctorServer struct {
	view  *clientconfig.Config
	facts serverFacts
	err   error
	// addr and held are heldServer's verdict.
	addr  string
	held  service.ListenerState
	label string
	// notice are the providers whose recorded server version is compared with
	// this server's: the lock keeps one version, the first answering server's.
	notice []string
	// why is set for a server that answered and that sync holds all the same.
	why string
}

func (s doctorServer) foreign() bool { return heldByOther(s.held) }

// named puts the server's name in front of each finding.
func (s doctorServer) named(findings []doctorFinding) []doctorFinding {
	if s.label != "" {
		for i := range findings {
			findings[i].Message = "server " + s.label + ": " + findings[i].Message
		}
	}
	return findings
}

// checkEachServer runs check on the servers in order. trusted leaves out a
// server whose address another program holds (#1998).
func checkEachServer(servers []doctorServer, trusted bool, check func(doctorServer) []doctorFinding) []doctorFinding {
	var out []doctorFinding
	for _, s := range servers {
		if !trusted || !s.foreign() {
			out = append(out, s.named(check(s))...)
		}
	}
	return out
}

// doctorProbe asks the servers once. With several it asks them as a dry-run
// sync does, so that the merged KB names, the holds and the entry names are the
// sync's; the returned config is then the merged one, and fleet is not nil.
func doctorProbe(dir string, cfg *clientconfig.Config, providers []string) (*clientconfig.Config, *serverFleet, []doctorServer) {
	if len(cfg.ServerNames()) < 2 {
		s := doctorServer{view: cfg, notice: providers}
		s.facts, s.err = enumerateKBs(cfg.ServerURL, cfg.Auth, cfg.Token, cfg.InsecureHTTPAllowed())
		s.addr, s.held = heldServer(cfg.ServerURL, s.facts, s.err)
		return cfg, nil, []doctorServer{s}
	}
	merged := *cfg
	fleet, _, err := syncFleetFacts(io.Discard, io.Discard, &merged, dir, providers, true)
	if fleet == nil {
		// A list that does not give every server a view; Load refuses it.
		return cfg, nil, nil
	}
	if err != nil {
		merged = *withMergedKnown(cfg)
	}
	// Doctor judges what is bound, held or not, as with one server.
	merged.HeldKBs = nil
	var servers []doctorServer
	noticed := false
	for _, fs := range fleet.servers {
		s := doctorServer{view: fs.view, facts: fs.answer.facts, err: fs.answer.healthErr, label: escapeControl(fs.view.ServerName)}
		var held holdError
		switch {
		case errors.Is(s.err, errUnlisted):
			s.err = nil
		case errors.As(s.err, &held):
			s.why, s.err = string(held), nil
		}
		if s.err == nil && !noticed {
			s.notice, noticed = providers, true
		}
		s.addr, s.held = heldServer(s.view.ServerURL, s.facts, s.err)
		servers = append(servers, s)
	}
	return &merged, fleet, servers
}

// ownedMCPEntry says whether entry is a name this client manages, and for which
// server when there are several.
func ownedMCPEntry(cfg *clientconfig.Config, fleet *serverFleet, entry string) (server string, ok bool) {
	if fleet == nil {
		return "", ownsMCPEntryName(cfg.ServerName, cfg.KnownKBs, entry)
	}
	if owner := fleet.owner[entry]; owner != "" {
		return owner, true
	}
	for _, s := range fleet.servers {
		if ownsMCPEntryName(s.view.ServerName, withRetainedKBs(s.view.KnownKBs, s.previous), entry) {
			return s.view.ServerName, true
		}
	}
	return "", false
}
