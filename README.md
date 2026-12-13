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

## Nested fields and loaders

A method on a result struct is a field. Read through a `graph.Loader`:
every key a level of the query asks for goes to one call, so a list of
50 courses makes one query for their teachers, not 50.

```go
var TeacherByID = graph.NewLoader("TeacherByID", func(ctx context.Context, ids []int64) (map[int64]*Teacher, error) {
	teachers, err := … // WHERE id IN (ids)
	return graph.ByKey(teachers, func(t *Teacher) int64 { return t.ID }), err
})

func (c CourseResult) Teacher(ctx context.Context) (*Teacher, error) { // Course.teacher
	return TeacherByID.Load(ctx, c.TeacherID)
}
```

Each request gets its own copy of a loader, so nothing loaded is shared
between requests. A key the map leaves out is null. For a model, or a type
of another package, add the field with `graph.Extend`, which takes the
access checks:

```go
graph.Extend("teacher", func(ctx context.Context, e models.Enrollment) (*Teacher, error) {
	return TeacherByID.Load(ctx, e.TeacherID)
}).Auth()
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

A method is a field when it is shaped like a resolver: `(ctx) (R, error)`
or `(ctx, Args) (R, error)`, on `T` or `*T`; others are ignored, as are a
model's. `graph.ExtendArgs` is `Extend` with arguments. `LoadMany` loads
several keys; `graph.GroupBy` builds a has-many loader's map;
`graph.NewLoader(name, fetch, graphql.Loader{Chunk: n})` caps the keys of
one call (1000). Outside a GraphQL request `Load` calls the function at
once.
