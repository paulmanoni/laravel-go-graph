package graph

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/paulmanoni/laravel-go-graph/graphql"
)

func isModel[Result any]() bool {
	t := reflect.TypeFor[Result]()
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	model := reflect.TypeFor[interface{ TableName() string }]()
	return t.Implements(model) || reflect.PointerTo(t).Implements(model)
}

func typedField[Args, Result any](name string, resolve func(context.Context, Args) (Result, error), model bool) (*graphql.FieldDef, error) {
	argsType := reflect.TypeFor[Args]()
	if !validName(name) {
		return nil, fmt.Errorf("%q is not a valid GraphQL name", name)
	}
	if resolve == nil {
		return nil, fmt.Errorf("the resolver is nil")
	}
	if argsType.Kind() != reflect.Struct {
		return nil, fmt.Errorf("the resolver's arguments must be a struct, not %s (use struct{} for none)", argsType)
	}
	args, err := argumentsFor(argsType)
	if err != nil {
		return nil, err
	}
	result, err := resultPlanOf(reflect.TypeFor[Result](), model)
	if err != nil {
		return nil, err
	}
	def := &graphql.FieldDef{Name: name, Type: result.typ}
	for _, arg := range args {
		copy := *arg.def
		def.Args = append(def.Args, &copy)
	}
	def.Resolve = func(ctx context.Context, params graphql.ResolveParams) (any, error) {
		var values Args
		if len(args) > 0 {
			dst := reflect.ValueOf(&values).Elem()
			for _, arg := range args {
				if raw := params.Args[arg.def.Name]; raw != nil {
					if err := arg.set(dst.Field(arg.index), raw); err != nil {
						return nil, NewError("BAD_USER_INPUT", fmt.Sprintf("%s %s", arg.def.Name, err))
					}
				}
			}
		}
		value, err := resolve(ctx, values)
		if err != nil {
			return nil, err
		}
		return result.value(reflect.ValueOf(value)), nil
	}
	return def, nil
}

var graphQLName = regexp.MustCompile(`^[_A-Za-z][_0-9A-Za-z]*$`)

func validName(name string) bool {
	return graphQLName.MatchString(name) && !strings.HasPrefix(name, "__")
}

// Arguments.

type argument struct {
	def   *graphql.ArgDef
	index int
	set   func(reflect.Value, any) error
}

var argumentPlans sync.Map // reflect.Type -> func() ([]argument, error)

func argumentsFor(t reflect.Type) ([]argument, error) {
	if cached, ok := argumentPlans.Load(t); ok {
		return cached.(func() ([]argument, error))()
	}
	plan := sync.OnceValues(func() ([]argument, error) { return buildArguments(t) })
	cached, _ := argumentPlans.LoadOrStore(t, plan)
	return cached.(func() ([]argument, error))()
}

func buildArguments(argsType reflect.Type) ([]argument, error) {
	var args []argument
	seen := map[string]bool{}
	for i := range argsType.NumField() {
		sf := argsType.Field(i)
		field, err := describeField(sf)
		if err != nil {
			return nil, err
		}
		if field.name == "" {
			continue
		}
		if seen[field.name] {
			return nil, fmt.Errorf("duplicate argument %q", field.name)
		}
		seen[field.name] = true
		t, err := inputType(sf.Type, field.id)
		if err != nil {
			return nil, fmt.Errorf("argument %s: %w", field.name, err)
		}
		if field.required {
			t = &graphql.NonNull{Of: t}
		}
		args = append(args, argument{
			def:   &graphql.ArgDef{Name: field.name, Type: t},
			index: i,
			set:   argumentSetter(sf.Type, field.id),
		})
	}
	return args, nil
}

type fieldOptions struct {
	name         string
	required, id bool
}

func describeField(field reflect.StructField) (fieldOptions, error) {
	var result fieldOptions
	if !field.IsExported() {
		return result, nil
	}
	parts := strings.Split(field.Tag.Get("graphql"), ",")
	jsonName, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	if parts[0] == "-" || (parts[0] == "" && jsonName == "-") {
		return result, nil
	}
	result.name = parts[0]
	if result.name == "" {
		result.name = jsonName
	}
	if result.name == "" {
		result.name = lowerCamel(field.Name)
	}
	if !validName(result.name) {
		return result, fmt.Errorf("invalid GraphQL field name %q on %s", result.name, field.Name)
	}
	for _, option := range parts[1:] {
		switch option {
		case "required":
			result.required = true
		case "type=ID":
			result.id = true
		default:
			return result, fmt.Errorf("unsupported graphql tag option %q on %s%s", option, field.Name, didYouMean(option, []string{"required", "type=ID"}))
		}
	}
	return result, nil
}

// lowerCamel is ID → id, UserID → userID, URLPath → urlPath, Name → name.
func lowerCamel(name string) string {
	runes := []rune(name)
	n := 0
	for n < len(runes) && unicode.IsUpper(runes[n]) {
		n++
	}
	switch {
	case n == len(runes):
		n = len(runes)
	case n > 1:
		n-- // keep the next word's capital
	}
	for i := range n {
		runes[i] = unicode.ToLower(runes[i])
	}
	return string(runes)
}

func inputType(t reflect.Type, id bool) (graphql.TypeDef, error) {
	switch t.Kind() {
	case reflect.Pointer:
		return inputType(t.Elem(), id)
	case reflect.Slice:
		item, err := inputType(t.Elem(), id)
		if err != nil {
			return nil, err
		}
		if t.Elem().Kind() != reflect.Pointer {
			item = &graphql.NonNull{Of: item}
		}
		return &graphql.List{Of: item}, nil
	default:
		return scalarType(t, id)
	}
}

func scalarType(t reflect.Type, id bool) (graphql.TypeDef, error) {
	switch t.Kind() {
	case reflect.String:
		if id {
			return graphql.ID, nil
		}
		return graphql.String, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if id {
			return graphql.ID, nil
		}
		return graphql.Int, nil
	case reflect.Bool:
		if !id {
			return graphql.Boolean, nil
		}
	case reflect.Float32, reflect.Float64:
		if !id {
			return graphql.Float, nil
		}
	}
	if id {
		return nil, fmt.Errorf("type=ID needs a string or an integer, not %s", t)
	}
	return nil, fmt.Errorf("unsupported GraphQL scalar %s", t)
}

func argumentSetter(t reflect.Type, id bool) func(reflect.Value, any) error {
	switch t.Kind() {
	case reflect.Pointer:
		elem := t.Elem()
		set := argumentSetter(elem, id)
		return func(dst reflect.Value, raw any) error {
			dst.Set(reflect.New(elem))
			return set(dst.Elem(), raw)
		}
	case reflect.Slice:
		elem := t.Elem()
		set := argumentSetter(elem, id)
		return func(dst reflect.Value, raw any) error {
			items, ok := raw.([]any)
			if !ok {
				items = []any{raw} // a single value given for a list
			}
			dst.Set(reflect.MakeSlice(t, len(items), len(items)))
			for i, value := range items {
				if value == nil {
					continue
				}
				if err := set(dst.Index(i), value); err != nil {
					return err
				}
			}
			return nil
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if id {
			return func(dst reflect.Value, raw any) error {
				n, err := integerID(raw)
				if err != nil {
					return err
				}
				return setInt(dst, n)
			}
		}
		return func(dst reflect.Value, raw any) error {
			n, ok := asInt64(raw)
			if !ok {
				return fmt.Errorf("must be an integer")
			}
			return setInt(dst, n)
		}
	case reflect.String:
		return func(dst reflect.Value, raw any) error { dst.SetString(fmt.Sprint(raw)); return nil }
	case reflect.Bool:
		return func(dst reflect.Value, raw any) error { dst.SetBool(raw.(bool)); return nil }
	default: // scalarType has checked that this is a float.
		return func(dst reflect.Value, raw any) error {
			switch v := raw.(type) {
			case float64:
				dst.SetFloat(v)
			default:
				n, _ := asInt64(raw)
				dst.SetFloat(float64(n))
			}
			return nil
		}
	}
}

func asInt64(raw any) (int64, bool) {
	switch v := raw.(type) {
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	}
	return 0, false
}

func integerID(raw any) (int64, error) {
	if n, ok := asInt64(raw); ok && n > 0 {
		return n, nil
	}
	value, _ := raw.(string)
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("must be a positive integer")
	}
	return id, nil
}

func setInt(dst reflect.Value, value int64) error {
	if dst.OverflowInt(value) {
		return fmt.Errorf("is out of range")
	}
	dst.SetInt(value)
	return nil
}

// Results.

type resultKey struct {
	t     reflect.Type
	model bool
}

// results caches each Go type's GraphQL type; goTypes is the way back,
// for Build's check that a schema never gives one name to two Go types.
var results = struct {
	sync.Mutex
	objects map[resultKey]*graphql.Object
	plans   map[resultKey]resultPlan
	goTypes map[*graphql.Object]resultKey
}{objects: map[resultKey]*graphql.Object{}, plans: map[resultKey]resultPlan{}, goTypes: map[*graphql.Object]resultKey{}}

type resultPlan struct {
	typ   graphql.TypeDef
	value func(reflect.Value) any
}

func resultPlanOf(t reflect.Type, model bool) (resultPlan, error) {
	results.Lock()
	defer results.Unlock()
	key := resultKey{t, model}
	if existing, ok := results.plans[key]; ok {
		return existing, nil
	}
	b := &resultBuilder{model: model, pending: map[reflect.Type]*graphql.Object{}}
	typ, err := b.build(t, false)
	if err != nil {
		return resultPlan{}, err
	}
	for t, object := range b.pending {
		results.objects[resultKey{t, model}] = object
		results.goTypes[object] = resultKey{t, model}
	}
	plan := resultPlan{typ: typ, value: resultReader(t)}
	results.plans[key] = plan
	return plan, nil
}

type resultBuilder struct {
	model   bool
	pending map[reflect.Type]*graphql.Object
}

func (b *resultBuilder) build(t reflect.Type, id bool) (graphql.TypeDef, error) {
	switch t.Kind() {
	case reflect.Pointer:
		return b.build(t.Elem(), id)
	case reflect.Slice:
		item, err := b.build(t.Elem(), id)
		if err != nil {
			return nil, err
		}
		if t.Elem().Kind() != reflect.Pointer && t.Elem().Kind() != reflect.Slice {
			item = &graphql.NonNull{Of: item}
		}
		read := resultReader(t.Elem())
		return &graphql.List{
			Of: item,
			Items: func(value any) (int, func(int) any, bool) {
				list, ok := value.(reflect.Value)
				if !ok {
					return 0, nil, false
				}
				return list.Len(), func(i int) any { return read(list.Index(i)) }, true
			},
		}, nil
	case reflect.Struct:
		if id {
			return nil, fmt.Errorf("type=ID needs a string or an integer, not %s", t)
		}
		return b.object(t)
	default:
		return scalarType(t, id)
	}
}

func (b *resultBuilder) object(t reflect.Type) (*graphql.Object, error) {
	key := resultKey{t, b.model}
	if existing := results.objects[key]; existing != nil {
		return existing, nil
	}
	if existing := b.pending[t]; existing != nil {
		return existing, nil
	}
	name := t.Name()
	if !b.model {
		name = strings.TrimSuffix(name, "Result")
	}
	if !validName(name) {
		return nil, fmt.Errorf("a result struct needs a name, not %s", t)
	}
	object := &graphql.Object{Name: name}
	b.pending[t] = object
	seen := map[string]bool{}
	for i := range t.NumField() {
		field := t.Field(i)
		if b.model && ((field.Name != "ID" && field.Tag.Get("graphql") == "") ||
			field.Tag.Get("model") != "" || strings.SplitN(field.Tag.Get("json"), ",", 2)[0] == "-") {
			continue
		}
		options, err := describeField(field)
		if err != nil {
			return nil, err
		}
		if options.name == "" {
			continue
		}
		if seen[options.name] {
			return nil, fmt.Errorf("duplicate field %s.%s", name, options.name)
		}
		seen[options.name] = true
		var typ graphql.TypeDef
		if b.model {
			scalar := field.Type
			for scalar.Kind() == reflect.Pointer {
				scalar = scalar.Elem()
			}
			typ, err = scalarType(scalar, options.id || field.Name == "ID")
		} else {
			typ, err = b.build(field.Type, options.id)
		}
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", name, options.name, err)
		}
		if options.required || (field.Type.Kind() != reflect.Pointer && field.Type.Kind() != reflect.Slice) {
			typ = &graphql.NonNull{Of: typ}
		}
		read := resultReader(field.Type)
		object.Fields = append(object.Fields, &graphql.FieldDef{
			Name:    options.name,
			Type:    typ,
			Trivial: true,
			Resolve: func(_ context.Context, params graphql.ResolveParams) (any, error) {
				return read(reflect.ValueOf(params.Source).Field(i)), nil
			},
		})
	}
	if len(object.Fields) == 0 {
		if b.model {
			return nil, fmt.Errorf("model %s shows no fields: give ID or a field a graphql tag", name)
		}
		return nil, fmt.Errorf("%s has no exported fields", name)
	}
	return object, nil
}

// checkNames is an error when two of the Go types behind defs' result
// types would have one GraphQL name.
func checkNames(defs []*graphql.FieldDef) error {
	results.Lock()
	defer results.Unlock()
	names := map[string]*graphql.Object{}
	var walk func(t graphql.TypeDef) error
	walk = func(t graphql.TypeDef) error {
		switch t := t.(type) {
		case *graphql.NonNull:
			return walk(t.Of)
		case *graphql.List:
			return walk(t.Of)
		case *graphql.Object:
			if other, ok := names[t.Name]; ok {
				if other != t {
					a, aok := results.goTypes[other]
					b, bok := results.goTypes[t]
					if aok && bok {
						return collision(t.Name, a, b)
					}
				}
				return nil
			}
			names[t.Name] = t
			for _, f := range t.Fields {
				if err := walk(f.Type); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, def := range defs {
		if err := walk(def.Type); err != nil {
			return err
		}
	}
	return nil
}

func collision(name string, a, b resultKey) error {
	return fmt.Errorf("GraphQL type %s would name both %s and %s; rename one (a FooResult struct is the type Foo)", name, typeLabel(a), typeLabel(b))
}

func typeLabel(k resultKey) string {
	label := k.t.PkgPath() + "." + k.t.Name()
	if k.model {
		label += " (as a model)"
	}
	return label
}

// resultReader turns a resolved Go value into what the engine serializes.
func resultReader(t reflect.Type) func(reflect.Value) any {
	switch t.Kind() {
	case reflect.Pointer:
		read := resultReader(t.Elem())
		return func(value reflect.Value) any {
			if value.IsNil() {
				return nil
			}
			return read(value.Elem())
		}
	case reflect.Slice:
		return func(value reflect.Value) any {
			if value.IsNil() {
				return nil
			}
			return value
		}
	case reflect.String:
		return func(value reflect.Value) any { return value.String() }
	case reflect.Bool:
		return func(value reflect.Value) any { return value.Bool() }
	case reflect.Float32, reflect.Float64:
		return func(value reflect.Value) any { return value.Float() }
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return func(value reflect.Value) any { return value.Int() }
	default:
		return reflect.Value.Interface
	}
}
