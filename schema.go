package graph

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/paulmanoni/laravel-go-graph/graphql"
)

func isModel[Result any]() bool { return isModelType(reflect.TypeFor[Result]()) }

// isModelType is t, or the type it points to or lists, a model: a type
// with TableName().
func isModelType(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	model := reflect.TypeFor[interface{ TableName() string }]()
	return t.Implements(model) || reflect.PointerTo(t).Implements(model)
}

func typedField[Args, Result any](name string, resolve func(context.Context, Args) (Result, error), model bool) (*graphql.FieldDef, error) {
	if resolve == nil {
		return nil, fmt.Errorf("the resolver is nil")
	}
	return typedFieldOn(name, func(ctx context.Context, _ any, args Args) (Result, error) { return resolve(ctx, args) }, model)
}

// typedFieldOn is typedField given the parent's value too (params.Source).
func typedFieldOn[Args, Result any](name string, resolve func(context.Context, any, Args) (Result, error), model bool) (*graphql.FieldDef, error) {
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
		if err := setArguments(args, reflect.ValueOf(&values).Elem(), params.Args); err != nil {
			return nil, err
		}
		value, err := resolve(ctx, params.Source, values)
		if err != nil {
			return nil, err
		}
		return result.value(reflect.ValueOf(value)), nil
	}
	return def, nil
}

// setArguments sets dst, an Args struct, from a field's coerced arguments.
func setArguments(args []argument, dst reflect.Value, raw map[string]any) error {
	for _, arg := range args {
		if v := raw[arg.def.Name]; v != nil {
			if err := arg.set(dst.FieldByIndex(arg.index), v); err != nil {
				return NewError("BAD_USER_INPUT", fmt.Sprintf("%s %s", arg.def.Name, err))
			}
		}
	}
	return nil
}

var graphQLName = regexp.MustCompile(`^[_A-Za-z][_0-9A-Za-z]*$`)

func validName(name string) bool {
	return graphQLName.MatchString(name) && !strings.HasPrefix(name, "__")
}

// Arguments.

type argument struct {
	def   *graphql.ArgDef
	index []int
	set   func(reflect.Value, any) error
}

var argumentPlans sync.Map // reflect.Type -> func() ([]argument, error)

func argumentsFor(t reflect.Type) ([]argument, error) {
	if cached, ok := argumentPlans.Load(t); ok {
		return cached.(func() ([]argument, error))()
	}
	plan := sync.OnceValues(func() ([]argument, error) {
		inputs.Lock()
		defer inputs.Unlock()
		fields, err := inputFields(t)
		if err != nil {
			return nil, err
		}
		args := make([]argument, len(fields))
		for i, f := range fields {
			args[i] = argument{def: &graphql.ArgDef{Name: f.name, Type: f.typ}, index: f.index, set: f.set}
		}
		return args, nil
	})
	cached, _ := argumentPlans.LoadOrStore(t, plan)
	return cached.(func() ([]argument, error))()
}

// fieldAt is an exported struct field, an embedded struct's included, with
// its path from the outer struct.
type fieldAt struct {
	reflect.StructField
	index []int
	opts  fieldOptions
}

// structFields are t's GraphQL fields in declaration order, those of the
// structs it embeds without a name of their own (graphql or json tag) in
// the embedding's place, as Go promotes them; an outer field hides an
// embedded one of the same name.
func structFields(t reflect.Type) ([]fieldAt, error) {
	var out []fieldAt
	taken := map[string]bool{}
	var walk func(t reflect.Type, prefix []int, hidden map[string]bool) error
	walk = func(t reflect.Type, prefix []int, hidden map[string]bool) error {
		// The names this level declares itself hide its embeddings' fields.
		own := maps.Clone(hidden)
		opts := make([]fieldOptions, t.NumField())
		for i := range t.NumField() {
			sf := t.Field(i)
			if sf.Anonymous && embeddable(sf) {
				continue
			}
			o, err := describeField(sf)
			if err != nil {
				return err
			}
			if o.name == "" || hidden[o.name] {
				continue
			}
			if own[o.name] {
				return fmt.Errorf("duplicate field %q in %s", o.name, typeName(t))
			}
			own[o.name], opts[i] = true, o
		}
		for i := range t.NumField() {
			sf := t.Field(i)
			index := append(slices.Clone(prefix), i)
			if sf.Anonymous && embeddable(sf) {
				if sf.Type.Kind() == reflect.Pointer {
					return fmt.Errorf("%s embeds *%s: embed it by value", typeName(t), typeName(sf.Type.Elem()))
				}
				if err := walk(sf.Type, index, own); err != nil {
					return err
				}
				continue
			}
			if name := opts[i].name; name != "" {
				if taken[name] {
					return fmt.Errorf("field %q of %s is also promoted from another embedded struct; name one with a graphql tag", name, typeName(t))
				}
				taken[name] = true
				out = append(out, fieldAt{StructField: sf, index: index, opts: opts[i]})
			}
		}
		return nil
	}
	return out, walk(t, nil, map[string]bool{})
}

// embeddable is an embedded struct whose fields are promoted: one with no
// graphql or json name of its own.
func embeddable(sf reflect.StructField) bool {
	t := sf.Type
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t == timeType {
		return false
	}
	name, _, _ := strings.Cut(sf.Tag.Get("graphql"), ",")
	jsonName, _, _ := strings.Cut(sf.Tag.Get("json"), ",")
	return name == "" && jsonName == ""
}

var timeType = reflect.TypeFor[time.Time]()

// Input objects. inputs is locked while an argument plan is built.

type inputField struct {
	name  string
	index []int
	typ   graphql.TypeDef
	set   func(reflect.Value, any) error
}

var inputs = struct {
	sync.Mutex
	objects map[reflect.Type]*graphql.InputObject
	fields  map[reflect.Type]*[]inputField
	goTypes map[*graphql.InputObject]reflect.Type
}{objects: map[reflect.Type]*graphql.InputObject{}, fields: map[reflect.Type]*[]inputField{}, goTypes: map[*graphql.InputObject]reflect.Type{}}

// inputFields are the arguments or input fields struct t gives.
func inputFields(t reflect.Type) ([]inputField, error) {
	fields, err := structFields(t)
	if err != nil {
		return nil, err
	}
	out := make([]inputField, 0, len(fields))
	for _, f := range fields {
		typ, err := inputType(f.Type, f.opts.id)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.opts.name, err)
		}
		if f.opts.required {
			typ = &graphql.NonNull{Of: typ}
		}
		out = append(out, inputField{name: f.opts.name, index: f.index, typ: typ, set: argumentSetter(f.Type, f.opts.id)})
	}
	return out, nil
}

// inputObject is struct t's input type: FooInput for Foo, UserFilterInput
// for Filter[User].
func inputObject(t reflect.Type) (*graphql.InputObject, error) {
	if existing := inputs.objects[t]; existing != nil {
		return existing, nil
	}
	name := typeName(t)
	if !strings.HasSuffix(name, "Input") {
		name += "Input"
	}
	if !validName(name) {
		return nil, fmt.Errorf("an input struct needs a name, not %s", t)
	}
	object := &graphql.InputObject{Name: name}
	plan := new([]inputField)
	inputs.objects[t], inputs.fields[t] = object, plan
	fields, err := inputFields(t)
	if err != nil {
		delete(inputs.objects, t)
		delete(inputs.fields, t)
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(fields) == 0 {
		delete(inputs.objects, t)
		delete(inputs.fields, t)
		return nil, fmt.Errorf("%s has no exported fields", name)
	}
	*plan = fields
	for _, f := range fields {
		object.Fields = append(object.Fields, &graphql.InputFieldDef{Name: f.name, Type: f.typ})
	}
	inputs.goTypes[object] = t
	return object, nil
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
	case reflect.Struct:
		if id {
			return nil, fmt.Errorf("type=ID needs a string or an integer, not %s", t)
		}
		return inputObject(t)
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
	case reflect.Struct:
		plan := inputs.fields[t] // filled by inputObject before any request
		return func(dst reflect.Value, raw any) error {
			values, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("must be an object")
			}
			for _, f := range *plan {
				if v := values[f.name]; v != nil {
					if err := f.set(dst.FieldByIndex(f.index), v); err != nil {
						return fmt.Errorf("%s %w", f.name, err)
					}
				}
			}
			return nil
		}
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
	name := typeName(t)
	if !b.model {
		name = strings.TrimSuffix(name, "Result")
	}
	if !validName(name) {
		return nil, fmt.Errorf("a result struct needs a name, not %s", t)
	}
	object := &graphql.Object{Name: name}
	b.pending[t] = object
	fields, err := structFields(t)
	if err != nil {
		return nil, err
	}
	for _, f := range fields {
		field, options := f.StructField, f.opts
		if b.model && ((field.Name != "ID" && field.Tag.Get("graphql") == "") ||
			field.Tag.Get("model") != "" || strings.SplitN(field.Tag.Get("json"), ",", 2)[0] == "-") {
			continue
		}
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
		read, index := resultReader(field.Type), f.index
		resolve := func(_ context.Context, params graphql.ResolveParams) (any, error) {
			return read(reflect.ValueOf(params.Source).Field(index[0])), nil
		}
		if len(index) > 1 {
			resolve = func(_ context.Context, params graphql.ResolveParams) (any, error) {
				return read(reflect.ValueOf(params.Source).FieldByIndex(index)), nil
			}
		}
		object.Fields = append(object.Fields, &graphql.FieldDef{
			Name:    options.name,
			Type:    typ,
			Trivial: true,
			Resolve: resolve,
		})
	}
	if err := b.methodFields(t, object); err != nil {
		return nil, err
	}
	if len(object.Fields) == 0 {
		if b.model {
			return nil, fmt.Errorf("model %s shows no fields: give ID or a field a graphql tag", name)
		}
		return nil, fmt.Errorf("%s has no exported fields", name)
	}
	return object, nil
}

var (
	contextType = reflect.TypeFor[context.Context]()
	errorType   = reflect.TypeFor[error]()
)

// methodFields adds t's resolver methods to object as fields: an exported
// method shaped like a root resolver, func (T) Name(ctx) (R, error) or
// func (T) Name(ctx, Args) (R, error), on T or *T, is the field name in
// lowerCamel. Other methods are not fields, nor are a model's: a model
// shows only its tagged fields.
func (b *resultBuilder) methodFields(t reflect.Type, object *graphql.Object) error {
	if b.model || isModelType(t) {
		return nil
	}
	taken := map[string]bool{}
	for _, f := range object.Fields {
		taken[f.Name] = true
	}
	pt := reflect.PointerTo(t)
	for i := range pt.NumMethod() {
		m := pt.Method(i)
		mt := m.Type // the receiver first
		if mt.NumIn() < 2 || mt.NumIn() > 3 || mt.In(1) != contextType || mt.NumOut() != 2 || mt.Out(1) != errorType {
			continue
		}
		name := lowerCamel(m.Name)
		label := object.Name + "." + name
		if taken[name] {
			return fmt.Errorf("%s is both a field and the method %s of %s; rename one or leave the field out with graphql:\"-\"", label, m.Name, typeName(t))
		}
		taken[name] = true
		var args []argument
		if mt.NumIn() == 3 {
			if mt.In(2).Kind() != reflect.Struct {
				return fmt.Errorf("%s: the method's arguments must be a struct, not %s", label, mt.In(2))
			}
			var err error
			if args, err = argumentsFor(mt.In(2)); err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
		}
		out := mt.Out(0)
		typ, err := b.build(out, false)
		if err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		if out.Kind() != reflect.Pointer && out.Kind() != reflect.Slice {
			typ = &graphql.NonNull{Of: typ}
		}
		def := &graphql.FieldDef{Name: name, Type: typ}
		for _, arg := range args {
			copy := *arg.def
			def.Args = append(def.Args, &copy)
		}
		read, index, withArgs, argsType := resultReader(out), m.Index, mt.NumIn() == 3, mt.In(mt.NumIn()-1)
		def.Resolve = func(ctx context.Context, params graphql.ResolveParams) (any, error) {
			recv := reflect.New(t)
			recv.Elem().Set(reflect.ValueOf(params.Source))
			in := []reflect.Value{reflect.ValueOf(&ctx).Elem()}
			if withArgs {
				values := reflect.New(argsType).Elem()
				if err := setArguments(args, values, params.Args); err != nil {
					return nil, err
				}
				in = append(in, values)
			}
			res := recv.Method(index).Call(in)
			if err, _ := res[1].Interface().(error); err != nil {
				return nil, err
			}
			return read(res[0]), nil
		}
		object.Fields = append(object.Fields, def)
	}
	return nil
}

// typeName is a Go type's GraphQL name: its name, and for an
// instantiation of a generic type its type arguments' names before its own
// (Page[User] is UserPage, Pair[User, Role] is UserRolePair, Page[[]User]
// is UserPage, Page[int64] is Int64Page).
func typeName(t reflect.Type) string { return genericName(t.Name()) }

func genericName(name string) string {
	base, args, ok := strings.Cut(name, "[")
	if !ok {
		return localName(name)
	}
	var b strings.Builder
	for _, arg := range splitTypeArgs(strings.TrimSuffix(args, "]")) {
		arg = strings.TrimLeft(strings.TrimSpace(arg), "*[]")
		if strings.HasPrefix(arg, "map[") {
			arg = "Map"
		}
		n := genericName(arg)
		if n == "" {
			continue
		}
		b.WriteString(strings.ToUpper(n[:1]) + n[1:])
	}
	b.WriteString(localName(base))
	return b.String()
}

// localName is a type's name without its package path.
func localName(name string) string {
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// splitTypeArgs splits a type argument list at its top-level commas.
func splitTypeArgs(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '[':
			depth++
		case ']':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// checkNames is an error when two of the Go types behind defs' types
// would have one GraphQL name.
func checkNames(defs []*graphql.FieldDef) error {
	results.Lock()
	defer results.Unlock()
	inputs.Lock()
	defer inputs.Unlock()
	names := map[string]graphql.NamedType{}
	label := func(t graphql.NamedType) (string, bool) {
		switch t := t.(type) {
		case *graphql.Object:
			k, ok := results.goTypes[t]
			return typeLabel(k), ok
		case *graphql.InputObject:
			gt, ok := inputs.goTypes[t]
			if !ok {
				return "", false
			}
			return gt.PkgPath() + "." + gt.Name() + " (as an input)", true
		}
		return "", false
	}
	var walk func(t graphql.TypeDef) error
	var walkArgs func(args []*graphql.ArgDef) error
	walk = func(t graphql.TypeDef) error {
		switch t := t.(type) {
		case *graphql.NonNull:
			return walk(t.Of)
		case *graphql.List:
			return walk(t.Of)
		case *graphql.Object, *graphql.InputObject:
			named := t.(graphql.NamedType)
			name := named.TypeName()
			if other, ok := names[name]; ok {
				if other != named {
					a, aok := label(other)
					b, bok := label(named)
					if aok && bok {
						return fmt.Errorf("GraphQL type %s would name both %s and %s; rename one (a FooResult struct is the type Foo)", name, a, b)
					}
				}
				return nil
			}
			names[name] = named
			if o, ok := t.(*graphql.Object); ok {
				for _, f := range o.Fields {
					if err := walkArgs(f.Args); err != nil {
						return err
					}
					if err := walk(f.Type); err != nil {
						return err
					}
				}
			}
			if o, ok := t.(*graphql.InputObject); ok {
				for _, f := range o.Fields {
					if err := walk(f.Type); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	walkArgs = func(args []*graphql.ArgDef) error {
		for _, a := range args {
			if err := walk(a.Type); err != nil {
				return err
			}
		}
		return nil
	}
	for _, def := range defs {
		if err := walkArgs(def.Args); err != nil {
			return err
		}
		if err := walk(def.Type); err != nil {
			return err
		}
	}
	return nil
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
