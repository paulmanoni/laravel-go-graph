package graph

import (
	"fmt"
	"reflect"

	"github.com/paulmanoni/laravel-go-graph/graphql"
)

// extension is a field Extend adds to the type of parent.
type extension struct {
	parent reflect.Type
	def    *graphql.FieldDef
}

// extend adds extensions to the schema's types. The result types are
// shared by every schema built in the process, so a schema with
// extensions gets its own copies of the types it reaches, and the fields
// go on those.
func extend(query, mutation *graphql.Object, extensions []extension) error {
	if len(extensions) == 0 {
		return nil
	}
	c := &typeCopier{copies: map[*graphql.Object]*graphql.Object{}}
	for _, root := range []*graphql.Object{query, mutation} {
		for i, f := range root.Fields {
			root.Fields[i] = c.field(f)
		}
	}
	// An extension's own result can bring in the type another one extends,
	// so apply them until none is left or none can be.
	left := extensions
	for len(left) > 0 {
		var next []extension
		for _, e := range left {
			targets := c.objectsOf(e.parent)
			if len(targets) == 0 {
				next = append(next, e)
				continue
			}
			def := c.field(e.def)
			for _, o := range targets {
				for _, f := range o.Fields {
					if f.Name == def.Name {
						return fmt.Errorf("graph.Extend(%q): %s already has a field %s", def.Name, o.Name, def.Name)
					}
				}
				o.Fields = append(o.Fields, def)
			}
		}
		if len(next) == len(left) {
			e := next[0]
			return fmt.Errorf("graph.Extend(%q): no field of the schema returns %s", e.def.Name, typeName(e.parent))
		}
		left = next
	}
	return nil
}

// typeCopier copies the object types a schema reaches.
type typeCopier struct {
	copies map[*graphql.Object]*graphql.Object // original → copy
}

func (c *typeCopier) field(f *graphql.FieldDef) *graphql.FieldDef {
	cp := *f
	cp.Type = c.typ(f.Type)
	return &cp
}

func (c *typeCopier) typ(t graphql.TypeDef) graphql.TypeDef {
	switch t := t.(type) {
	case *graphql.NonNull:
		return &graphql.NonNull{Of: c.typ(t.Of)}
	case *graphql.List:
		cp := *t
		cp.Of = c.typ(t.Of)
		return &cp
	case *graphql.Object:
		return c.object(t)
	}
	return t
}

func (c *typeCopier) object(o *graphql.Object) *graphql.Object {
	if cp, ok := c.copies[o]; ok {
		return cp
	}
	cp := *o
	c.copies[o] = &cp
	cp.Fields = make([]*graphql.FieldDef, len(o.Fields))
	for i, f := range o.Fields {
		cp.Fields[i] = c.field(f)
	}
	return &cp
}

// objectsOf are the copies of the object types built from Go type t.
func (c *typeCopier) objectsOf(t reflect.Type) []*graphql.Object {
	results.Lock()
	defer results.Unlock()
	var out []*graphql.Object
	for original, cp := range c.copies {
		if results.goTypes[original].t == t {
			out = append(out, cp)
		}
	}
	return out
}
