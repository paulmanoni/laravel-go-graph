package graph

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/paulmanoni/laravel-go-graph/graphql"
)

type Member struct {
	ID   int64 `graphql:",type=ID"`
	Name string
}

type Role struct{ Title string }

// Meta is embedded: its fields are promoted, as Go promotes them.
type Meta struct {
	Total int
	Page  int
}

type Page[T any] struct {
	Meta
	Items []T
}

type Pair[A, B any] struct {
	First  A
	Second B
}

// Filter is a generic input: Filter[Member] is the type MemberFilterInput.
type Filter[T any] struct {
	Search *string
	IDs    []int64 `graphql:"ids,type=ID"`
}

type Paging struct {
	Limit  int `graphql:",required"`
	Offset int
}

type ListArgs[T any] struct {
	Paging            // promoted: limit, offset
	Filter *Filter[T] // an input object
	Sort   []SortBy   // a list of input objects
}

type SortBy struct {
	Field string `graphql:",required"`
	Desc  bool
}

func TestGenericNames(t *testing.T) {
	for typ, want := range map[reflect.Type]string{
		reflect.TypeFor[Page[Member]]():              "MemberPage",
		reflect.TypeFor[Page[*Member]]():             "MemberPage",
		reflect.TypeFor[Page[[]Member]]():            "MemberPage",
		reflect.TypeFor[Pair[Member, Role]]():        "MemberRolePair",
		reflect.TypeFor[Page[Pair[Member, Role]]]():  "MemberRolePairPage",
		reflect.TypeFor[Page[int64]]():               "Int64Page",
		reflect.TypeFor[Member]():                    "Member",
		reflect.TypeFor[Filter[map[string]Member]](): "MapFilter",
	} {
		if got := typeName(typ); got != want {
			t.Errorf("%s: %s, want %s", typ, got, want)
		}
	}
}

func TestGenericArgsAndResults(t *testing.T) {
	var got ListArgs[Member]
	members := Query("members", func(_ context.Context, args ListArgs[Member]) (Page[Member], error) {
		got = args
		return Page[Member]{Meta: Meta{Total: 2, Page: 1}, Items: []Member{{ID: 1, Name: "Ann"}, {ID: 2, Name: "Bo"}}}, nil
	})
	pair := Query("pair", func(context.Context, struct{}) (Pair[Member, Role], error) {
		return Pair[Member, Role]{First: Member{ID: 3, Name: "Cy"}, Second: Role{Title: "admin"}}, nil
	})
	server, err := Build(Config{}, members, pair)
	if err != nil {
		t.Fatal(err)
	}
	res := server.Execute(t.Context(), graphql.Request{Query: `{
		members(limit: 10, offset: 5, filter: {search: "a", ids: ["1", "2"]}, sort: [{field: "name", desc: true}]) {
			total page items { id name }
		}
		pair { first { name } second { title } }
	}`})
	if len(res.Errors) != 0 {
		t.Fatalf("errors: %+v", res.Errors)
	}
	data, _ := json.Marshal(res.Data)
	want := `{"members":{"total":2,"page":1,"items":[{"id":"1","name":"Ann"},{"id":"2","name":"Bo"}]},"pair":{"first":{"name":"Cy"},"second":{"title":"admin"}}}`
	if string(data) != want {
		t.Errorf("data:\n%s\nwant\n%s", data, want)
	}
	if got.Limit != 10 || got.Offset != 5 || got.Filter == nil || *got.Filter.Search != "a" ||
		!reflect.DeepEqual(got.Filter.IDs, []int64{1, 2}) || !reflect.DeepEqual(got.Sort, []SortBy{{Field: "name", Desc: true}}) {
		t.Errorf("args: %+v filter %+v", got, got.Filter)
	}
	sdl := server.Schema().SDL()
	for _, s := range []string{"type MemberPage", "type MemberRolePair", "input MemberFilterInput", "input SortByInput",
		"members(limit: Int!, offset: Int, filter: MemberFilterInput, sort: [SortByInput!]): MemberPage"} {
		if !strings.Contains(sdl, s) {
			t.Errorf("schema lacks %q:\n%s", s, sdl)
		}
	}
}

// One generic type instantiated twice is two GraphQL types.
func TestTwoInstantiations(t *testing.T) {
	members := Query("members", func(context.Context, struct{}) (Page[Member], error) { return Page[Member]{}, nil })
	roles := Query("roles", func(context.Context, struct{}) (Page[Role], error) { return Page[Role]{}, nil })
	server, err := Build(Config{}, members, roles)
	if err != nil {
		t.Fatal(err)
	}
	if server.Schema().Type("MemberPage") == nil || server.Schema().Type("RolePage") == nil {
		t.Fatal("want MemberPage and RolePage")
	}
}

func TestInputObjectErrors(t *testing.T) {
	type Bad struct{ Filter *Filter[Member] }
	type Ptr struct{ *Paging }
	ok := func(context.Context, Bad) (bool, error) { return true, nil }
	if _, err := Build(Config{}, Query("a", ok)); err != nil {
		t.Fatal(err)
	}
	_, err := Build(Config{}, Query("b", func(context.Context, Ptr) (bool, error) { return true, nil }))
	if err == nil || !strings.Contains(err.Error(), "embed it by value") {
		t.Fatalf("got %v", err)
	}
	res := execute(t, Config{}, `{ c(sort: [{desc: true}]) }`, Query("c", func(context.Context, ListArgs[Role]) (bool, error) { return true, nil }))
	if len(res.Errors) == 0 {
		t.Fatal("a missing required input field must fail")
	}
}
