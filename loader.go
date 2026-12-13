package graph

import (
	"context"

	"github.com/paulmanoni/laravel-go-graph/graphql"
)

// Loader loads values by key in batches, to read a field's rows for a
// whole list in one query instead of one per item. Declare it once, at
// package level; each request gets its own copy, so what it loads is kept
// for that request only:
//
//	var UserByID = graph.NewLoader("UserByID", func(ctx context.Context, ids []int64) (map[int64]*User, error) {
//		users, err := … // one query: WHERE id IN (ids)
//		return graph.ByKey(users, func(u *User) int64 { return u.ID }), err
//	})
//
//	func (c CourseResult) Instructor(ctx context.Context) (*User, error) {
//		return UserByID.Load(ctx, c.InstructorID)
//	}
//
// Every key a level of the query asks for goes to one call of fetch;
// a key asked for twice is fetched once. A key fetch's map leaves out
// loads as V's zero value (nil for a pointer: null). fetch's error is
// the error of each field waiting for it. Outside a GraphQL request
// Load calls fetch at once.
type Loader[K comparable, V any] struct {
	name  string
	fetch func(context.Context, []K) (map[K]V, error)
	opts  []graphql.Loader
}

// NewLoader is a loader of fetch's values, named name in traces. opts
// sets how many keys one call of fetch takes at most
// (graphql.Loader{Chunk: n}; 1000 by default).
func NewLoader[K comparable, V any](name string, fetch func(ctx context.Context, keys []K) (map[K]V, error), opts ...graphql.Loader) *Loader[K, V] {
	if fetch == nil {
		panic("graph.NewLoader(" + name + "): fetch is nil")
	}
	return &Loader[K, V]{name: name, fetch: fetch, opts: opts}
}

// Load is key's value, loaded with the other keys the request asks for
// meanwhile, or kept from an earlier load in the request.
func (l *Loader[K, V]) Load(ctx context.Context, key K) (V, error) {
	return l.request(ctx).Load(ctx, key)
}

// LoadMany is the values of keys, in their order, loaded together with the
// other keys the request asks for meanwhile.
func (l *Loader[K, V]) LoadMany(ctx context.Context, keys []K) ([]V, error) {
	return l.request(ctx).LoadMany(ctx, keys)
}

// request is the request's loader.
func (l *Loader[K, V]) request(ctx context.Context) *graphql.LoaderOf[K, V] {
	return graphql.Scoped(ctx, l, func() *graphql.LoaderOf[K, V] {
		return graphql.NewLoader(l.name, l.fetch, l.opts...)
	})
}

// ByKey maps rows by key, for a loader of one row per key (a belongs-to or
// has-one relation). Of two rows with one key, the last wins.
func ByKey[K comparable, V any](rows []V, key func(V) K) map[K]V {
	out := make(map[K]V, len(rows))
	for _, r := range rows {
		out[key(r)] = r
	}
	return out
}

// GroupBy groups rows by key, in their order, for a loader of many rows per
// key (a has-many relation).
func GroupBy[K comparable, V any](rows []V, key func(V) K) map[K][]V {
	out := map[K][]V{}
	for _, r := range rows {
		k := key(r)
		out[k] = append(out[k], r)
	}
	return out
}
