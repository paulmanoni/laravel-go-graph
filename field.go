package graph

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/paulmanoni/laravel-go-graph/graphql"
	"go.laravel.com/auth"
	"go.laravel.com/feature"
	"go.laravel.com/view"
)

// Guard is an access check run before a field resolves: its error makes
// the field null, with the error at its path.
type Guard = func(ctx context.Context) error

// Field is a query or mutation with its access checks, as Query and
// Mutation make it. Its methods return a changed copy.
type Field struct {
	name      string
	mutation  bool
	parent    reflect.Type // Extend's type; nil for a root field
	build     func() (*graphql.FieldDef, error)
	flag      *feature.Flag[feature.Global, bool]
	auth      bool
	can       []string
	guards    []string
	authorize []Guard
}

// Query is a field of the Query type, resolved by resolve. Args, a struct,
// gives its arguments and Result its type:
//
//	graph.Query("courses", func(ctx context.Context, args CourseArgs) ([]Course, error) { … })
//
// A struct field is an argument or a result field named by its graphql
// tag, then its json tag, then its name in lowerCamel; graphql:"-" or
// json:"-" leaves it out. Tag options: required (NonNull argument) and
// type=ID. A result struct named FooResult is the type Foo. A model (a
// type with TableName()) shows only ID and the fields with a graphql tag.
func Query[Args, Result any](name string, resolve func(context.Context, Args) (Result, error)) Field {
	return typed(name, false, resolve)
}

// Mutation is a field of the Mutation type; see Query.
func Mutation[Args, Result any](name string, resolve func(context.Context, Args) (Result, error)) Field {
	return typed(name, true, resolve)
}

// Extend adds the field name to the GraphQL type of Parent, a struct some
// field of the schema returns, resolved from the parent's value. It is
// for a type that cannot have a resolver method: a model, or a type of
// another package. The access checks chain as on a root field:
//
//	graph.Extend("academicLevel", func(ctx context.Context, e models.Education) (*settings.AcademicLevel, error) {
//		return AcademicLevelByID.Load(ctx, e.AcademicLevelID)
//	}).Auth()
//
// Resolve through a Loader so a list of parents makes one query, not one
// per item.
func Extend[Parent, Result any](name string, resolve func(context.Context, Parent) (Result, error)) Field {
	var call func(context.Context, Parent, struct{}) (Result, error)
	if resolve != nil {
		call = func(ctx context.Context, p Parent, _ struct{}) (Result, error) { return resolve(ctx, p) }
	}
	return ExtendArgs(name, call)
}

// ExtendArgs is Extend for a field with arguments: Args, a struct, gives
// them as in Query.
func ExtendArgs[Parent, Args, Result any](name string, resolve func(context.Context, Parent, Args) (Result, error)) Field {
	parent := reflect.TypeFor[Parent]()
	return Field{name: name, parent: parent, build: func() (*graphql.FieldDef, error) {
		if parent.Kind() != reflect.Struct {
			return nil, fmt.Errorf("the parent must be a struct type, not %s", parent)
		}
		if resolve == nil {
			return nil, fmt.Errorf("the resolver is nil")
		}
		return typedFieldOn(name, func(ctx context.Context, source any, args Args) (Result, error) {
			p, ok := source.(Parent)
			if !ok {
				var zero Result
				return zero, fmt.Errorf("graph: %s resolved on a %T, not a %s", name, source, parent)
			}
			return resolve(ctx, p, args)
		}, isModel[Result]())
	}}
}

// QueryDef adds a field written by hand to the Query type, with the same
// access checks as the others.
func QueryDef(def *graphql.FieldDef) Field { return raw(def, false) }

// MutationDef adds a field written by hand to the Mutation type.
func MutationDef(def *graphql.FieldDef) Field { return raw(def, true) }

func typed[Args, Result any](name string, mutation bool, resolve func(context.Context, Args) (Result, error)) Field {
	return Field{name: name, mutation: mutation, build: func() (*graphql.FieldDef, error) {
		return typedField(name, resolve, isModel[Result]())
	}}
}

func raw(def *graphql.FieldDef, mutation bool) Field {
	return Field{name: def.Name, mutation: mutation, build: func() (*graphql.FieldDef, error) {
		copy := *def
		return &copy, nil
	}}
}

// Feature hides the field behind a feature flag: while it is off, the
// field fails with ErrUnavailable.
func (f Field) Feature(flag *feature.Flag[feature.Global, bool]) Field {
	f.flag = flag
	return f
}

// Auth requires a signed-in user: a guest gets ErrUnauthenticated.
func (f Field) Auth() Field {
	f.auth = true
	return f
}

// Can requires a signed-in user whose Can(permission string) bool allows
// each permission: a guest gets ErrUnauthenticated, a user without one
// ErrForbidden.
func (f Field) Can(permissions ...string) Field {
	f.can = append(slices.Clone(f.can), permissions...)
	return f
}

// Guard runs guards registered by name in Config.Guards, in order.
func (f Field) Guard(names ...string) Field {
	f.guards = append(slices.Clone(f.guards), names...)
	return f
}

// Authorize runs check, after the other access checks.
func (f Field) Authorize(check Guard) Field {
	f.authorize = append(slices.Clone(f.authorize), check)
	return f
}

// Def is the field as the engine takes it, with its access checks, for a
// schema built by hand. A field naming a Guard needs Build or Serve, where
// the guards are registered.
func (f Field) Def() (*graphql.FieldDef, error) {
	def, err := f.def(nil)
	if err != nil {
		return nil, fmt.Errorf("graph: %s: %w", f.name, err)
	}
	return def, nil
}

// MustDef is Def that panics on a mistake in the field's declaration.
func (f Field) MustDef() *graphql.FieldDef {
	def, err := f.Def()
	if err != nil {
		panic(err)
	}
	return def
}

// def builds the field with its checks: feature, auth, can, named guards,
// authorize, then the field's own Guard.
func (f Field) def(guards map[string]Guard) (*graphql.FieldDef, error) {
	def, err := f.build()
	if err != nil {
		return nil, err
	}
	checks := make([]Guard, 0, 4+len(f.guards)+len(f.authorize))
	if flag := f.flag; flag != nil {
		checks = append(checks, func(ctx context.Context) error { return featureActive(ctx, flag) })
	}
	if f.auth || len(f.can) > 0 {
		checks = append(checks, signedIn)
	}
	if len(f.can) > 0 {
		perms := f.can
		checks = append(checks, func(ctx context.Context) error { return userCan(ctx, perms) })
	}
	for _, name := range f.guards {
		g := guards[name]
		if g == nil {
			return nil, fmt.Errorf("guard %q is not registered in graph.Config.Guards%s", name, didYouMean(name, mapKeys(guards)))
		}
		checks = append(checks, g)
	}
	checks = append(checks, f.authorize...)
	if def.Guard != nil {
		checks = append(checks, def.Guard)
	}
	if len(checks) == 0 {
		return def, nil
	}
	def.Guard = func(ctx context.Context) error {
		for _, check := range checks {
			if err := check(ctx); err != nil {
				return err
			}
		}
		return nil
	}
	return def, nil
}

// featureActive is nil while flag is on.
var featureActive = func(ctx context.Context, flag *feature.Flag[feature.Global, bool]) error {
	active, err := feature.For(feature.Global{}).Active(ctx, flag)
	if err != nil {
		return fmt.Errorf("graph: reading feature flag: %w", err)
	}
	if !active {
		return ErrUnavailable
	}
	return nil
}

var signedIn = func(ctx context.Context) error {
	if auth.ID(ctx) == "" {
		return ErrUnauthenticated
	}
	return nil
}

// currentUser is the signed-in user, a *U, or nil.
var currentUser = func(ctx context.Context) any {
	if f, ok := view.Funcs(ctx)["user"].(func() any); ok {
		return f()
	}
	return nil
}

func userCan(ctx context.Context, perms []string) error {
	user := currentUser(ctx)
	if user == nil {
		return ErrUnauthenticated
	}
	u, ok := user.(interface{ Can(string) bool })
	if !ok {
		return fmt.Errorf("graph: Can needs the user type %T to have a Can(string) bool method", user)
	}
	for _, p := range perms {
		if !u.Can(p) {
			return ErrForbidden
		}
	}
	return nil
}
