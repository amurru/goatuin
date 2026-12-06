package jsonschema

import "testing"

func encode(t *testing.T, schema Schema) string {
	t.Helper()
	got, err := Marshal(schema)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return string(got)
}

// Mirrors json_schema_test.gleam: object_with_required_and_optional_properties_test
func TestObjectWithRequiredAndOptionalProperties(t *testing.T) {
	schema := Object(
		Prop("name", String()),
		Optional(Prop("age", Integer())),
	)
	want := `{"type":"object","properties":{"name":{"type":"string"},"age":{"type":"integer"}},"required":["name"]}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// The blueprint's worked example: a required string property plus an optional
// constrained integer, with required emitted before the type fields end.
func TestObjectWithOptionalConstrainedProperty(t *testing.T) {
	schema := Object(
		Prop("name", String()),
		Optional(Prop("age", Integer().MinimumInt(0))),
	)
	want := `{"type":"object","properties":{"name":{"type":"string"},"age":{"minimum":0,"type":"integer"}},"required":["name"]}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Mirrors json_schema_test.gleam: description_test
func TestDescription(t *testing.T) {
	schema := Object(
		Prop("name", String().Description("The name of the person")),
	)
	want := `{"type":"object","properties":{"name":{"description":"The name of the person","type":"string"}},"required":["name"]}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Mirrors json_schema_test.gleam: enum_on_property_test
func TestEnumOnProperty(t *testing.T) {
	schema := String().EnumStrings("high", "med", "low")
	want := `{"enum":["high","med","low"],"type":"string"}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Mirrors json_schema_test.gleam: enum_on_array_items_test
func TestEnumOnArrayItems(t *testing.T) {
	schema := Array(String().EnumStrings("red", "green", "blue"))
	want := `{"type":"array","items":{"enum":["red","green","blue"],"type":"string"}}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Mirrors json_schema_test.gleam: nested_array_item_constraints_test
func TestNestedArrayItemConstraints(t *testing.T) {
	schema := Array(
		Array(Integer()).MinItems(2).MaxItems(2),
	).MaxItems(10)
	want := `{"maxItems":10,"type":"array","items":{"minItems":2,"maxItems":2,"type":"array","items":{"type":"integer"}}}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Mirrors json_schema_test.gleam: numeric_bounds_test
func TestNumericBounds(t *testing.T) {
	schema := Integer().MinimumInt(1).MaximumInt(50)
	want := `{"minimum":1,"maximum":50,"type":"integer"}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestFloatBounds(t *testing.T) {
	schema := Float().MinimumFloat(0.5).MaximumFloat(9.5)
	want := `{"minimum":0.5,"maximum":9.5,"type":"number"}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Mirrors json_schema_test.gleam: integer_and_float_type_names_test
func TestIntegerAndFloatTypeNames(t *testing.T) {
	if got, want := encode(t, Integer()), `{"type":"integer"}`; got != want {
		t.Fatalf("integer: got %s want %s", got, want)
	}
	if got, want := encode(t, Float()), `{"type":"number"}`; got != want {
		t.Fatalf("float: got %s want %s", got, want)
	}
	if got, want := encode(t, Boolean()), `{"type":"boolean"}`; got != want {
		t.Fatalf("boolean: got %s want %s", got, want)
	}
	if got, want := encode(t, Null()), `{"type":"null"}`; got != want {
		t.Fatalf("null: got %s want %s", got, want)
	}
}

// Mirrors json_schema_test.gleam: union_test
func TestUnion(t *testing.T) {
	schema := Union(String(), Null())
	want := `{"type":["string","null"]}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestUnionOfContainerTypes(t *testing.T) {
	schema := Union(Array(String()), Object(Prop("id", Integer())), Null())
	want := `{"type":["array","object","null"]}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Mirrors json_schema_test.gleam: additional_properties_test
func TestAdditionalProperties(t *testing.T) {
	base := `{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]`
	props := []Property{Prop("name", String())}
	cases := []struct {
		name   string
		schema Schema
		want   string
	}{
		{"default omits the field", Object(props...), base + `}`},
		{"explicit allow", Object(props...).AllowAdditionalProps(), base + `,"additionalProperties":true}`},
		{"disallow", Object(props...).DisallowAdditionalProps(), base + `,"additionalProperties":false}`},
		{"constrained", Object(props...).ConstrainAdditionalProps(String()), base + `,"additionalProperties":{"type":"string"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := encode(t, tc.schema); got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestObjectAlwaysEmitsRequiredEvenWhenEmpty(t *testing.T) {
	want := `{"type":"object","properties":{},"required":[]}`
	if got := encode(t, Object()); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// The recorded text_only fixture pins the suggest_command confidence
// property bytes: description, then the enum constraint, then the type.
func TestSuggestCommandConfidenceMatchesFixture(t *testing.T) {
	schema := String().
		EnumStrings("high", "med", "low").
		Description("Confidence level in the suggested command")
	want := `{"description":"Confidence level in the suggested command","enum":["high","med","low"],"type":"string"}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// The recorded text_only fixture pins read_file's limit property bytes:
// description, integer bounds as bare integers, then the type.
func TestReadFileLimitMatchesFixture(t *testing.T) {
	schema := Integer().
		MinimumInt(1).
		MaximumInt(1000).
		Description("Maximum number of lines to read from the file (default: 100, max 1000). Ignored if reading a directory.")
	want := `{"description":"Maximum number of lines to read from the file (default: 100, max 1000). Ignored if reading a directory.","minimum":1,"maximum":1000,"type":"integer"}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Constraints serialize in application order, not sorted order, and the
// description always comes first even when it was applied last.
func TestConstraintApplicationOrderAndDescriptionFirst(t *testing.T) {
	schema := String().
		MaximumInt(50).
		MinimumInt(1).
		Description("bounds")
	want := `{"description":"bounds","maximum":50,"minimum":1,"type":"string"}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// The fixture request bodies carry literal '>', '<', '&' and non-ASCII
// characters, so schema serialization must not HTML-escape or unicode-escape.
func TestNoHTMLEscaping(t *testing.T) {
	schema := String().Description("a > b < c & d — e")
	want := `{"description":"a > b < c & d — e","type":"string"}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestBranchingDoesNotMutateBaseSchema(t *testing.T) {
	base := String().MinimumInt(1)
	withMax := base.MaximumInt(2)
	withMaxOther := base.MaximumInt(3)
	if got, want := encode(t, withMax), `{"minimum":1,"maximum":2,"type":"string"}`; got != want {
		t.Fatalf("withMax: got %s want %s", got, want)
	}
	if got, want := encode(t, withMaxOther), `{"minimum":1,"maximum":3,"type":"string"}`; got != want {
		t.Fatalf("withMaxOther: got %s want %s", got, want)
	}
	if got, want := encode(t, base), `{"minimum":1,"type":"string"}`; got != want {
		t.Fatalf("base: got %s want %s", got, want)
	}
}

func TestEnumArbitraryJSONValues(t *testing.T) {
	schema := Null().Enum("text", 42, true, nil)
	want := `{"enum":["text",42,true,null],"type":"null"}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestPatternConstraint(t *testing.T) {
	schema := String().Pattern(`^[a-z]+$`)
	want := `{"pattern":"^[a-z]+$","type":"string"}`
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestTextWithBackslashTab(t *testing.T) {
	// The read_file description quotes a literal backslash-t sequence; the
	// JSON encoding must escape the backslash, not emit a tab character.
	schema := String().Description("followed by a `\\t` (tab) character")
	want := "{\"description\":\"followed by a `\\\\t` (tab) character\",\"type\":\"string\"}"
	if got := encode(t, schema); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
