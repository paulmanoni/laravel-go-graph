package graph

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/paulmanoni/laravel-go-graph/graphql"
	"go.laravel.com/feature"
	"go.laravel.com/validation"
)

func execute(t *testing.T, cfg Config, query string, fields ...Field) *graphql.Response {
	t.Helper()
	server, err := Build(cfg, fields...)
	if err != nil {
		t.Fatal(err)
	}
	return server.Execute(t.Context(), graphql.Request{Query: query})
}

func errorCode(res *graphql.Response) string {
	if len(res.Errors) == 0 {
		return ""
	}
	code, _ := res.Errors[0].Extensions["code"].(string)
	return code
}

func TestQueryBindsArgumentsAndReusesResultType(t *testing.T) {
	type Filter struct {
		Search *string `graphql:"search"`
		Levels []int   `graphql:"levels"`
	}
	type CourseResult struct {
		Name   string `json:"name"`
		Rating *int   `json:"rating"`
		Secret string `json:"-"`
	}
	courses := Query("courses", func(_ context.Context, args Filter) ([]CourseResult, error) {
		if args.Search == nil || *args.Search != "go" || !reflect.DeepEqual(args.Levels, []int{1, 2}) {
			t.Errorf("unexpected args: %+v", args)
		}
		return []CourseResult{{Name: "Go"}}, nil
	})
	course := Query("course", func(context.Context, struct{}) (CourseResult, error) {
		return CourseResult{Name: "Go"}, nil
	})
	res := execute(t, Config{}, `{ courses(search: "go", levels: [1, 2]) { name rating } course { name } }`, courses, course)
	if len(res.Errors) != 0 {
		t.Fatalf("errors: %+v", res.Errors)
	}
	res = execute(t, Config{}, `{ course { secret } }`, course)
	if len(res.Errors) == 0 {
		t.Fatal(`a json:"-" field was exposed`)
	}
}

type Record struct {
	ID       int64  `json:"id"`
	Name     string `json:"name" graphql:"name"`
	Email    string `json:"email"`
	Secret   string `json:"-" graphql:"secret"`
	Relation string `graphql:"relation" model:"belongs_to"`
}

func (Record) TableName() string { return "records" }

func TestModelShowsOnlyIDAndTaggedFields(t *testing.T) {
	f := Query("record", func(context.Context, struct{}) (Record, error) { return Record{ID: 1, Name: "Example"}, nil })
	def, err := f.def(nil)
	if err != nil {
		t.Fatal(err)
	}
	object := def.Type.(*graphql.Object)
	if object.Name != "Record" || len(object.Fields) != 2 || object.Fields[0].Name != "id" || object.Fields[1].Name != "name" {
		t.Fatalf("unexpected model shape: %+v", object.Fields)
	}
	if id := object.Fields[0].Type.(*graphql.NonNull).Of; id != graphql.ID {
		t.Errorf("id is %v, want ID", id)
	}
}

func TestIntegerIDArgument(t *testing.T) {
	type Args struct {
		ID int64 `graphql:"id,required,type=ID"`
	}
	f := Query("item", func(_ context.Context, a Args) (string, error) { return "item", nil })
	if res := execute(t, Config{}, `{ item(id: "7") }`, f); len(res.Errors) != 0 {
		t.Fatalf("errors: %+v", res.Errors)
	}
	res := execute(t, Config{}, `{ item(id: "-1") }`, f)
	if errorCode(res) != "BAD_USER_INPUT" || !strings.Contains(res.Errors[0].Message, "positive integer") {
		t.Fatalf("got %+v", res.Errors)
	}
}

// Two Go types that would share one GraphQL name fail at build, naming both.
func TestNameCollisionIsAnError(t *testing.T) {
	type Order struct{ ID int64 }
	a := Query("a", func(context.Context, struct{}) (Order, error) { return Order{}, nil })
	b := func() Field {
		type Order struct{ Total int }
		return Query("b", func(context.Context, struct{}) (Order, error) { return Order{}, nil })
	}()
	_, err := Build(Config{}, a, b)
	if err == nil || !strings.Contains(err.Error(), "GraphQL type Order would name both") {
		t.Fatalf("got %v", err)
	}
}

func TestBootErrors(t *testing.T) {
	ok := func(context.Context, struct{}) (string, error) { return "", nil }
	cases := []struct {
		fields []Field
		want   string
	}{
		{[]Field{Query("a", ok).Guard("isAplicant")}, `Query.a: guard "isAplicant" is not registered in graph.Config.Guards (did you mean "isApplicant"?)`},
		{[]Field{Query("a", ok), Query("a", ok)}, "Query.a is declared twice"},
		{[]Field{Query("bad-name", ok)}, "not a valid GraphQL name"},
		{[]Field{Query("a", func(context.Context, int) (string, error) { return "", nil })}, "arguments must be a struct"},
		{[]Field{Query("a", func(context.Context, struct {
			X int `graphql:"x,requird"`
		}) (string, error) {
			return "", nil
		})}, `unsupported graphql tag option "requird" on X (did you mean "required"?)`},
	}
	guards := Config{Guards: map[string]Guard{"isApplicant": func(context.Context) error { return nil }}}
	for _, c := range cases {
		_, err := Build(guards, c.fields...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("got %v, want %q", err, c.want)
		}
	}
}

func TestGuardRunsOnlyForItsField(t *testing.T) {
	reached := false
	resolve := func(context.Context, struct{}) (string, error) { reached = true; return "ok", nil }
	cfg := Config{Guards: map[string]Guard{"isApplicant": func(context.Context) error { return NewError("NOT_APPLICANT", "applicant required") }}}
	fields := []Field{Query("private", resolve).Guard("isApplicant"), Query("public", resolve)}
	res := execute(t, cfg, "{ private }", fields...)
	if reached || errorCode(res) != "NOT_APPLICANT" || res.Errors[0].Message != "applicant required" {
		t.Fatalf("guard did not stop the resolver: %+v, reached=%v", res.Errors, reached)
	}
	if res := execute(t, cfg, "{ public }", fields...); !reached || len(res.Errors) != 0 {
		t.Fatalf("guard affected another field: %+v", res.Errors)
	}
}

type permUser struct{ perms []string }

func (u *permUser) Can(p string) bool {
	for _, x := range u.perms {
		if x == p {
			return true
		}
	}
	return false
}

func stub[T any](t *testing.T, v *T, with T) {
	old := *v
	*v = with
	t.Cleanup(func() { *v = old })
}

func TestAccessChain(t *testing.T) {
	var user any
	stub(t, &currentUser, func(context.Context) any { return user })
	stub(t, &signedIn, func(context.Context) error {
		if user == nil {
			return ErrUnauthenticated
		}
		return nil
	})
	flagOn := true
	stub(t, &featureActive, func(context.Context, *feature.Flag[feature.Global, bool]) error {
		if !flagOn {
			return ErrUnavailable
		}
		return nil
	})
	var order []string
	field := Mutation("apply", func(context.Context, struct{}) (bool, error) { return true, nil }).
		Feature(&feature.Flag[feature.Global, bool]{}).
		Can("jobs.apply").
		Authorize(func(context.Context) error { order = append(order, "authorize"); return nil })
	run := func() string {
		return errorCode(execute(t, Config{}, "mutation { apply }", field))
	}
	if got := run(); got != "UNAUTHENTICATED" {
		t.Errorf("guest: %q", got)
	}
	user = &permUser{}
	if got := run(); got != "FORBIDDEN" {
		t.Errorf("without permission: %q", got)
	}
	user = &permUser{perms: []string{"jobs.apply"}}
	if got := run(); got != "" || len(order) != 1 {
		t.Errorf("allowed: %q, authorize ran %d times", got, len(order))
	}
	flagOn = false
	if got := run(); got != "UNAVAILABLE" || len(order) != 1 {
		t.Errorf("flag off: %q", got)
	}
}

func TestErrorsAreMaskedOutsideDebug(t *testing.T) {
	boom := Query("boom", func(context.Context, struct{}) (string, error) { return "", errors.New("dial tcp: refused") })
	res := execute(t, Config{}, "{ boom }", boom)
	if errorCode(res) != "INTERNAL" || res.Errors[0].Message != "Internal server error." {
		t.Fatalf("got %+v", res.Errors)
	}
	res = execute(t, Config{Debug: true}, "{ boom }", boom)
	if res.Errors[0].Message != "dial tcp: refused" {
		t.Fatalf("debug: %+v", res.Errors)
	}
}

func TestValidationErrors(t *testing.T) {
	var invalid validation.Errors
	invalid.Add("email", "The email field is required.")
	f := Mutation("signUp", func(context.Context, struct{}) (bool, error) { return false, Invalid(invalid) })
	res := execute(t, Config{}, "mutation { signUp }", f)
	if errorCode(res) != "VALIDATION" || res.Errors[0].Message != "The email field is required." {
		t.Fatalf("got %+v", res.Errors)
	}
	fields := res.Errors[0].Extensions["validation"].(map[string][]string)
	if len(fields["email"]) != 1 {
		t.Fatalf("validation: %+v", fields)
	}
}

func TestLowerCamel(t *testing.T) {
	for in, want := range map[string]string{"ID": "id", "Name": "name", "UserID": "userID", "URLPath": "urlPath", "X": "x"} {
		if got := lowerCamel(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func BenchmarkList(b *testing.B) {
	type Filter struct {
		Limit int `graphql:"limit,required"`
	}
	type ItemResult struct {
		ID    int64 `graphql:"id,type=ID"`
		Name  string
		Level int
	}
	items := make([]ItemResult, 20)
	for i := range items {
		items[i] = ItemResult{ID: int64(i + 1), Name: "Level", Level: i}
	}
	server, err := Build(Config{}, Query("items", func(_ context.Context, a Filter) ([]ItemResult, error) { return items[:a.Limit], nil }))
	if err != nil {
		b.Fatal(err)
	}
	req := graphql.Request{Query: `{ items(limit: 20) { id name level } }`}
	if res := server.Execute(b.Context(), req); len(res.Errors) != 0 {
		b.Fatal(res.Errors)
	}
	b.ReportAllocs()
	for b.Loop() {
		server.Execute(b.Context(), req)
	}
}

func TestDef(t *testing.T) {
	def := Query("hello", func(context.Context, struct{ Name string }) (string, error) { return "hi", nil }).MustDef()
	if def.Name != "hello" || len(def.Args) != 1 || def.Args[0].Name != "name" {
		t.Fatalf("got %+v", def)
	}
	if _, err := Query("x", func(context.Context, struct{}) (string, error) { return "", nil }).Guard("g").Def(); err == nil {
		t.Fatal("a named guard needs Build")
	}
}
