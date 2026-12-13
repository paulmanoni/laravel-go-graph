# laravel-go-graph

GraphQL for [go.laravel.com](https://go.laravel.com) apps. A typed Go
resolver is the schema; access checks chain on each field.

```go
type CourseArgs struct {
	Search *string
	Limit  int `graphql:",required"`
}

type CourseResult struct { // the GraphQL type Course
	ID   int64 `graphql:",type=ID"`
	Name string
}

func Courses(ctx context.Context, args CourseArgs) ([]CourseResult, error) { … }
```

```go
laravel.Run(laravel.Options{
	Packages: []laravel.Package{graph.New()},
	Routes: laravel.Routes{API: func(route *routing.Router, cfg *config.Config) {
		graph.Serve(route, "/graphql",
			graph.Query("courses", Courses),
			graph.Mutation("enroll", Enroll).Can("courses.enroll"),
		)
	}},
})
```

```sh
go get github.com/paulmanoni/laravel-go-graph
```

## Generics and input objects

Generic structs work as arguments and results. An instantiation is named
after its type arguments, and a struct argument is an input object:

```go
type Page[T any] struct {
	Meta          // embedded: total and page are promoted
	Items []T
}

type ListArgs[T any] struct {
	Paging              // limit, offset
	Filter *Filter[T]   // input MemberFilterInput
}

graph.Query("members", func(ctx context.Context, args ListArgs[Member]) (Page[Member], error) { … })
// members(limit: Int!, offset: Int, filter: MemberFilterInput): MemberPage
```

## Access

```go
graph.Mutation("applyJob", jobs.Apply).
	Feature(flags.Applications). // off: UNAVAILABLE
	Auth().                      // guest: UNAUTHENTICATED
	Can("jobs.apply").           // user.Can("jobs.apply") false: FORBIDDEN
	Guard("isApplicant").        // registered in graph.Config.Guards
	Authorize(func(ctx context.Context) error { … })
```

They run in that order. A guard that is not registered, a bad tag or an
unsupported type panics in `graph.Serve`, at boot, naming the field.

## Errors

Return `graph.NewError(code, message)`, `graph.ErrNotFound`,
`graph.Invalid(validationErrors)` or a `web.Errorf(4xx, …)` to show a
message and a code in `extensions.code`. A missing row is `NOT_FOUND`.
Anything else is logged and shown as `Internal server error.` unless the
app runs with Debug.

## Schema

```sh
go run . graph:schema
```

## Reference

| Go | GraphQL |
|---|---|
| `string`, `int*`, `bool`, `float*` | `String`, `Int`, `Boolean`, `Float` |
| `graphql:",type=ID"` | `ID` (an int is decoded and must be positive) |
| non-pointer result field | `T!` |
| pointer or slice | nullable |
| `graphql:",required"` on an argument | `T!` |
| struct in arguments | input object `FooInput` |
| embedded struct (no name tag) | its fields promoted, as in Go |
| `Page[User]`, `Pair[User, Role]` | `UserPage`, `UserRolePair` |
| a model (has `TableName()`) | only `ID` and fields with a `graphql` tag |

Names: the `graphql` tag, then the `json` tag, then the field in
lowerCamel (`UserID` is `userID`). `graphql:"-"` or `json:"-"` leaves a
field out. A struct named `FooResult` is the type `Foo`; two Go types with
one GraphQL name in a schema is an error.

The engine is the `graphql` subpackage (copied from vuka's web module,
MIT), so the module has no vuka dependency.

`graph.Config` holds `Guards`, `Debug`, `Introspection` (on with Debug)
and `Limits`. `graph.Build(cfg, fields...)` gives the `*graphql.Server`
without an app, for tests. `Field.Def()` gives a field as a `*graphql.FieldDef`, for a schema built by
hand; `graph.QueryDef(def)` adds a hand-written
`*graphql.FieldDef` with the same checks.
