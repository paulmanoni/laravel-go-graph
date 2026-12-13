// Package graph serves GraphQL from a go.laravel.com app. Typed Go
// resolvers are the schema; access checks chain on each field:
//
//	laravel.Run(laravel.Options{
//		Packages: []laravel.Package{graph.New()},
//		Routes: laravel.Routes{API: func(route *routing.Router, cfg *config.Config) {
//			graph.Serve(route, "/graphql",
//				graph.Query("courses", courses.Index),
//				graph.Mutation("applyJob", jobs.Apply).Can("jobs.apply"),
//			)
//		}},
//	})
package graph

import (
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/paulmanoni/laravel-go-graph/graphql"
	"go.laravel.com"
	"go.laravel.com/routing"
)

// Config configures the GraphQL servers of an app.
type Config struct {
	// Guards are the checks fields name with Guard("name").
	Guards map[string]Guard
	// Debug shows resolver errors' messages to clients and turns on
	// introspection. A package registered in an app follows the app's
	// Debug as well.
	Debug bool
	// Introspection allows __schema and __type queries outside Debug.
	Introspection bool
	// Limits bounds each query's depth and complexity; zero is the
	// engine's defaults.
	Limits graphql.Limits
}

// Build is the GraphQL server for fields. Each mistake in a field's
// declaration is an error naming the field.
func Build(cfg Config, fields ...Field) (*graphql.Server, error) {
	query := &graphql.Object{Name: "Query"}
	mutation := &graphql.Object{Name: "Mutation"}
	seen := map[string]bool{}
	var extensions []extension
	for _, f := range fields {
		if f.parent != nil {
			def, err := f.def(cfg.Guards)
			if err != nil {
				return nil, fmt.Errorf("graph: graph.Extend(%q) on %s: %w", f.name, f.parent, err)
			}
			extensions = append(extensions, extension{f.parent, def})
			continue
		}
		root := query
		if f.mutation {
			root = mutation
		}
		label := root.Name + "." + f.name
		if seen[label] {
			return nil, fmt.Errorf("graph: %s is declared twice", label)
		}
		seen[label] = true
		def, err := f.def(cfg.Guards)
		if err != nil {
			return nil, fmt.Errorf("graph: %s: %w", label, err)
		}
		root.Fields = append(root.Fields, def)
	}
	if len(query.Fields) == 0 {
		// A schema needs a query type with a field.
		query.Fields = []*graphql.FieldDef{{Name: "_empty", Type: graphql.Boolean}}
	}
	all := append(slices.Clone(query.Fields), mutation.Fields...)
	for _, e := range extensions {
		all = append(all, e.def)
	}
	if err := checkNames(all); err != nil {
		return nil, fmt.Errorf("graph: %w", err)
	}
	if err := extend(query, mutation, extensions); err != nil {
		return nil, fmt.Errorf("graph: %w", err)
	}
	schema := graphql.SchemaConfig{Query: query}
	if len(mutation.Fields) > 0 {
		schema.Mutation = mutation
	}
	s, err := graphql.NewSchema(schema)
	if err != nil {
		return nil, fmt.Errorf("graph: %w", err)
	}
	return graphql.NewServer(graphql.Config{
		Schema:        s,
		Limits:        cfg.Limits,
		Introspection: cfg.Debug || cfg.Introspection,
		Present:       present(cfg.Debug),
	})
}

// Package is the GraphQL package of a go.laravel.com app.
type Package struct {
	cfg Config

	mu      sync.Mutex
	debug   bool
	servers []served
}

type served struct {
	path   string
	server *graphql.Server
}

var current atomic.Pointer[Package]

// New returns the package, for laravel.Options.Packages. The package New
// made last is the one Serve uses.
func New(cfg ...Config) *Package {
	p := &Package{}
	if len(cfg) > 0 {
		p.cfg = cfg[0]
	}
	current.Store(p)
	return p
}

// Register follows the app's Debug and adds the graph:schema command.
func (p *Package) Register(app *laravel.Registrar) error {
	p.mu.Lock()
	p.debug = app.Config().App.Debug
	p.mu.Unlock()
	app.Commands(schemaCommand{p})
	return nil
}

func (p *Package) config() Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	cfg := p.cfg
	cfg.Debug = cfg.Debug || p.debug
	return cfg
}

// Serve routes a GraphQL server for fields at path (GET and POST) and
// returns the route, for its name and middleware:
//
//	graph.Serve(route, "/graphql", fields...).Middleware(throttle)
//
// The schema is built here, at boot: a mistake in a field panics with the
// field's name rather than failing the first request.
func Serve(route *routing.Router, path string, fields ...Field) *routing.Route {
	p := current.Load()
	if p == nil {
		p = New()
	}
	server, err := Build(p.config(), fields...)
	if err != nil {
		panic(fmt.Sprintf("graph.Serve(%q): %v", path, err))
	}
	p.mu.Lock()
	p.servers = append(slices.Clone(p.servers), served{path, server})
	p.mu.Unlock()
	return route.Handle(path, server)
}
