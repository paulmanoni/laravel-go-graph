package graph

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The loader tests' domain: courses with a teacher and lessons, each read
// through a loader that records its calls' keys.

type Teacher struct {
	ID   int64 `graphql:",type=ID"`
	Name string
}

type Lesson struct {
	Title    string
	CourseID int64 `graphql:"-"`
}

type CourseResult struct {
	ID        int64 `graphql:",type=ID"`
	Name      string
	TeacherID int64 `graphql:"-"`
}

type calls struct {
	mu   sync.Mutex
	keys map[string][][]int64
}

func (c *calls) record(name string, keys []int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.keys == nil {
		c.keys = map[string][][]int64{}
	}
	c.keys[name] = append(c.keys[name], slices.Clone(keys))
}

func (c *calls) of(name string) [][]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.keys[name]
}

var loaderCalls calls

var teacherByID = NewLoader("TeacherByID", func(_ context.Context, ids []int64) (map[int64]*Teacher, error) {
	loaderCalls.record("TeacherByID", ids)
	var rows []*Teacher
	for _, id := range ids {
		if id != 404 {
			rows = append(rows, &Teacher{ID: id, Name: "T" + string(rune('0'+id))})
		}
	}
	return ByKey(rows, func(t *Teacher) int64 { return t.ID }), nil
})

var lessonsByCourse = NewLoader("LessonsByCourse", func(_ context.Context, ids []int64) (map[int64][]Lesson, error) {
	loaderCalls.record("LessonsByCourse", ids)
	var rows []Lesson
	for _, id := range ids {
		for i := range int(id) {
			rows = append(rows, Lesson{Title: "L" + string(rune('a'+i)), CourseID: id})
		}
	}
	return GroupBy(rows, func(l Lesson) int64 { return l.CourseID }), nil
})

// Teacher is Course.teacher: a method field read through a loader.
func (c CourseResult) Teacher(ctx context.Context) (*Teacher, error) {
	return teacherByID.Load(ctx, c.TeacherID)
}

type LessonArgs struct {
	First int `graphql:",required"`
}

// Lessons is Course.lessons(first: Int!): a method field with arguments.
func (c *CourseResult) Lessons(ctx context.Context, args LessonArgs) ([]Lesson, error) {
	all, err := lessonsByCourse.Load(ctx, c.ID)
	return all[:min(args.First, len(all))], err
}

// Not fields: they don't have a resolver's shape.
func (c CourseResult) Label() string                          { return c.Name }
func (c CourseResult) Save(ctx context.Context) error         { return nil }
func (c CourseResult) lower(ctx context.Context) (int, error) { return 0, nil }

func courses(n int) Field {
	return Query("courses", func(context.Context, struct{}) ([]CourseResult, error) {
		var out []CourseResult
		for i := 1; i <= n; i++ {
			out = append(out, CourseResult{ID: int64(i), Name: "C", TeacherID: int64(i%3 + 1)})
		}
		return out, nil
	})
}

func TestMethodFieldsBatchThroughLoaders(t *testing.T) {
	loaderCalls = calls{}
	res := execute(t, Config{}, `{ courses { id teacher { name } lessons(first: 2) { title } } }`, courses(6))
	if len(res.Errors) != 0 {
		t.Fatalf("errors: %+v", res.Errors)
	}
	if got := loaderCalls.of("TeacherByID"); len(got) != 1 || len(got[0]) != 3 {
		t.Errorf("TeacherByID: want one call of the 3 distinct keys, got %v", got)
	}
	if got := loaderCalls.of("LessonsByCourse"); len(got) != 1 || len(got[0]) != 6 {
		t.Errorf("LessonsByCourse: want one call of 6 keys, got %v", got)
	}
	data, _ := json.Marshal(res.Data)
	if !strings.HasPrefix(string(data), `{"courses":[{"id":"1","teacher":{"name":"T2"},"lessons":[{"title":"La"}]},{"id":"2","teacher":{"name":"T3"},"lessons":[{"title":"La"},{"title":"Lb"}]}`) {
		t.Errorf("data: %s", data)
	}
}

func TestMethodFieldsInSchema(t *testing.T) {
	server, err := Build(Config{}, courses(1))
	if err != nil {
		t.Fatal(err)
	}
	sdl := server.Schema().SDL()
	for _, want := range []string{"teacher: Teacher\n", "lessons(first: Int!): [Lesson!]\n"} {
		if !strings.Contains(sdl, want) {
			t.Errorf("schema lacks %q:\n%s", want, sdl)
		}
	}
	for _, not := range []string{"label", "save", "lower", "teacherID"} {
		if strings.Contains(sdl, not) {
			t.Errorf("schema has %q:\n%s", not, sdl)
		}
	}
}

type TotalResult struct {
	Count int `graphql:"total"`
}

func (TotalResult) Total(context.Context) (int, error) { return 0, nil }

func TestMethodAndFieldOneName(t *testing.T) {
	_, err := Build(Config{}, Query("t", func(context.Context, struct{}) (TotalResult, error) { return TotalResult{}, nil }))
	if err == nil || !strings.Contains(err.Error(), "Total.total is both a field and the method Total") {
		t.Fatalf("got %v", err)
	}
}

// Enrollment is a model: its methods are never fields; Extend adds them.
type Enrollment struct {
	ID        int64 `graphql:"id"`
	TeacherID int64
}

func (Enrollment) TableName() string { return "enrollments" }

func (e Enrollment) Teacher(ctx context.Context) (*Teacher, error) {
	return teacherByID.Load(ctx, e.TeacherID)
}

func enrollments() Field {
	return Query("enrollments", func(context.Context, struct{}) ([]Enrollment, error) {
		return []Enrollment{{ID: 1, TeacherID: 1}, {ID: 2, TeacherID: 2}, {ID: 3, TeacherID: 404}}, nil
	})
}

func TestExtend(t *testing.T) {
	loaderCalls = calls{}
	teacher := Extend("teacher", func(ctx context.Context, e Enrollment) (*Teacher, error) {
		return teacherByID.Load(ctx, e.TeacherID)
	})
	res := execute(t, Config{}, `{ enrollments { id teacher { name } } }`, enrollments(), teacher)
	if len(res.Errors) != 0 {
		t.Fatalf("errors: %+v", res.Errors)
	}
	data, _ := json.Marshal(res.Data)
	if want := `{"enrollments":[{"id":"1","teacher":{"name":"T1"}},{"id":"2","teacher":{"name":"T2"}},{"id":"3","teacher":null}]}`; string(data) != want {
		t.Errorf("data:\n%s\nwant\n%s", data, want)
	}
	if got := loaderCalls.of("TeacherByID"); len(got) != 1 {
		t.Errorf("want one batch, got %v", got)
	}

	// The extension is this schema's: another schema's Enrollment has none.
	plain, err := Build(Config{}, enrollments())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.Schema().SDL(), "teacher") {
		t.Errorf("a schema without the extension shows it:\n%s", plain.Schema().SDL())
	}
}

func TestExtendArgsAndAccess(t *testing.T) {
	type Args struct {
		Upper bool
	}
	label := ExtendArgs("label", func(_ context.Context, e Enrollment, a Args) (string, error) {
		if a.Upper {
			return "E", nil
		}
		return "e", nil
	})
	secret := Extend("secret", func(context.Context, Enrollment) (string, error) { return "s", nil }).
		Authorize(func(context.Context) error { return NewError("FORBIDDEN", "no") })
	res := execute(t, Config{}, `{ enrollments { label(upper: true) secret } }`, enrollments(), label, secret)
	if errorCode(res) != "FORBIDDEN" {
		t.Errorf("want FORBIDDEN on secret, got %+v", res.Errors)
	}
	data, _ := json.Marshal(res.Data)
	if !strings.Contains(string(data), `"label":"E"`) {
		t.Errorf("data: %s", data)
	}
}

func TestExtendErrors(t *testing.T) {
	stray := Extend("x", func(context.Context, Teacher) (int, error) { return 0, nil })
	if _, err := Build(Config{}, enrollments(), stray); err == nil || !strings.Contains(err.Error(), "no field of the schema returns Teacher") {
		t.Errorf("an extension of a type the schema lacks: got %v", err)
	}
	dup := Extend("id", func(context.Context, Enrollment) (int, error) { return 0, nil })
	if _, err := Build(Config{}, enrollments(), dup); err == nil || !strings.Contains(err.Error(), "already has a field id") {
		t.Errorf("an extension over a field: got %v", err)
	}
	ptr := Extend("y", func(context.Context, *Enrollment) (int, error) { return 0, nil })
	if _, err := Build(Config{}, enrollments(), ptr); err == nil || !strings.Contains(err.Error(), "must be a struct type") {
		t.Errorf("a pointer parent: got %v", err)
	}
	// Extending a type only an extension brings in works.
	teacher := Extend("teacher", func(ctx context.Context, e Enrollment) (*Teacher, error) { return nil, nil })
	initials := Extend("initials", func(_ context.Context, t Teacher) (string, error) { return t.Name[:1], nil })
	if _, err := Build(Config{}, enrollments(), initials, teacher); err != nil {
		t.Errorf("chained extensions: %v", err)
	}
}

func TestLoadOutsideARequest(t *testing.T) {
	loaderCalls = calls{}
	got, err := teacherByID.Load(t.Context(), 2)
	if err != nil || got == nil || got.Name != "T2" {
		t.Fatalf("got %+v, %v", got, err)
	}
	many, err := teacherByID.LoadMany(t.Context(), []int64{1, 404, 3})
	if err != nil || len(many) != 3 || many[1] != nil || many[2].Name != "T3" {
		t.Fatalf("got %+v, %v", many, err)
	}
	if n := len(loaderCalls.of("TeacherByID")); n != 2 {
		t.Errorf("want 2 calls, got %d", n)
	}
}

func TestLoaderPerRequest(t *testing.T) {
	loaderCalls = calls{}
	for range 2 {
		if res := execute(t, Config{}, `{ courses { teacher { name } } }`, courses(3)); len(res.Errors) != 0 {
			t.Fatal(res.Errors)
		}
	}
	if n := len(loaderCalls.of("TeacherByID")); n != 2 {
		t.Errorf("each request loads its own: want 2 calls, got %d", n)
	}
}
