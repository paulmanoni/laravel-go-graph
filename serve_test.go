package graph_test

import (
	"context"
	"testing"

	graph "github.com/paulmanoni/laravel-go-graph"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
)

type CourseResult struct {
	ID   int64 `graphql:"id,type=ID"`
	Name string
}

func app(t *testing.T) *laraveltest.Client {
	return laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{graph.New()},
		Routes: laravel.Routes{API: func(route *routing.Router, cfg *config.Config) {
			graph.Serve(route, "/graphql",
				graph.Query("courses", func(context.Context, struct{}) ([]CourseResult, error) {
					return []CourseResult{{ID: 1, Name: "Go"}}, nil
				}),
				graph.Mutation("enroll", func(context.Context, struct{}) (bool, error) { return true, nil }).Auth(),
			)
		}},
	})
}

func TestServeOnAPIRoutes(t *testing.T) {
	c := app(t)
	c.PostJSON("/api/graphql", map[string]any{"query": "{ courses { id name } }"}).
		AssertJSONPath("data.courses.0.id", "1").
		AssertJSONPath("data.courses.0.name", "Go")
	c.PostJSON("/api/graphql", map[string]any{"query": "mutation { enroll }"}).
		AssertJSONPath("errors.0.extensions.code", "UNAUTHENTICATED")
}

func TestSchemaCommand(t *testing.T) {
	app(t).Command("graph:schema").
		AssertSuccessful().
		AssertOutputContains("# /graphql").
		AssertOutputContains("courses: [Course!]").
		AssertOutputContains("enroll: Boolean")
}
