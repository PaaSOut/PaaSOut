package ui

import (
	"context"

	"github.com/hillelcoren/paasout/internal/migrate"
)

// Hooks for the external tests (package ui_test, which can import cmds to register commands).

func (s *Server) Host() string   { return s.host }
func (s *Server) Token() string  { return s.token }
func (s *Server) Cookie() string { return s.cookie }

func (s *Server) DemoPlan(ctx context.Context) *migrate.Plan { return s.demo.lastPlan(ctx) }
func (s *Server) DemoPlanJSON() []byte                       { b, _ := s.demo.planJSON(); return b }
func (s *Server) DemoDir() string                            { return s.demo.dir }
func (s *Server) DemoState(ctx context.Context, screen string) (map[string]any, error) {
	return s.demo.state(ctx, screen)
}

var DemoScreens = demoScreens

const DemoBill = demoBill
