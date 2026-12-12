package graph

import (
	"context"
	"errors"
	"fmt"

	"go.laravel.com/console"
)

// schemaCommand prints the schema of each server the app serves, in SDL.
type schemaCommand struct{ p *Package }

func (schemaCommand) Name() string        { return "graph:schema" }
func (schemaCommand) Description() string { return "Print the GraphQL schema of each endpoint" }

func (c schemaCommand) Run(ctx context.Context, out *console.Console) error {
	c.p.mu.Lock()
	servers := c.p.servers
	c.p.mu.Unlock()
	if len(servers) == 0 {
		return errors.New("no GraphQL endpoint is served: call graph.Serve in your routes")
	}
	for i, s := range servers {
		if i > 0 {
			fmt.Fprintln(out.Stdout(), "")
		}
		fmt.Fprintf(out.Stdout(), "# %s\n%s", s.path, s.server.Schema().SDL())
	}
	return nil
}
