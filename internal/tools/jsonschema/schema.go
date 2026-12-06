// Package jsonschema ports atuin_ai_core/json_schema.gleam: a small builder
// for the tool-parameter JSON Schemas sent to upstream models.
//
// Tool schemas are prompt bytes - they sit in the cached prefix - so this
// package is a byte oracle, not a general-purpose JSON Schema library. It
// reproduces the Gleam serializer's field order exactly:
//
//   - "description" first, when present;
//   - then constraints in application order (the first applied appears first),
//     because the Gleam builder prepends constraints and then folds them back
//     into application order at serialization time;
//   - then the type fields: "type", "items", "properties", "required",
//     "additionalProperties".
//
// Encoding deliberately disables HTML escaping. The recorded OpenRouter
// fixtures carry literal '>' and non-ASCII characters in tool descriptions,
// so callers that marshal a Schema through encoding/json must set
// Encoder.SetEscapeHTML(false). Marshal does that for the schema node itself.
package jsonschema

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// Schema is one JSON Schema node: a type plus optional annotations and
// constraints. Builders return modified copies, mirroring the Gleam
// `Schema(type_, description, constraints)` record.
type Schema struct {
	typ         schemaType
	description string
	hasDesc     bool
	constraints []Constraint
}

// schemaType is the unexported representation of the Gleam `Type` union.
type schemaType interface {
	isSchemaType()
}

// scalarType is a JSON scalar (string, integer, boolean, null or number).
type scalarType string

func (scalarType) isSchemaType() {}

const (
	typeString  scalarType = "string"
	typeInteger scalarType = "integer"
	typeBoolean scalarType = "boolean"
	typeNull    scalarType = "null"
	typeNumber  scalarType = "number"
)

// objectType is a JSON object with ordered properties and an
// additionalProperties policy.
type objectType struct {
	properties []Property
	additional additionalProperties
}

func (objectType) isSchemaType() {}

// arrayType is a JSON array with a single item schema.
type arrayType struct {
	items Schema
}

func (arrayType) isSchemaType() {}

// unionType is a JSON Schema type union. Only the branch type names survive,
// matching the Gleam implementation.
type unionType struct {
	typeNames []string
}

func (unionType) isSchemaType() {}

// Property is a named schema plus whether it is required.
type Property struct {
	Name     string
	Schema   Schema
	Required bool
}

// Prop creates a required property.
func Prop(name string, schema Schema) Property {
	return Property{Name: name, Schema: schema, Required: true}
}

// Optional marks a property as not required.
func Optional(property Property) Property {
	property.Required = false
	return property
}

// Optional marks a property as not required.
func (p Property) Optional() Property {
	p.Required = false
	return p
}

// additionalProperties is the Gleam `AdditionalProperties` union.
type additionalProperties struct {
	kind   additionalKind
	schema Schema
}

type additionalKind int

const (
	allowAny additionalKind = iota
	allowExplicit
	disallow
	withSchema
)

// String creates a string schema.
func String() Schema { return Schema{typ: typeString} }

// Integer creates an integer schema.
func Integer() Schema { return Schema{typ: typeInteger} }

// Boolean creates a boolean schema.
func Boolean() Schema { return Schema{typ: typeBoolean} }

// Float creates a number schema. The wire type name is "number".
func Float() Schema { return Schema{typ: typeNumber} }

// Null creates a null schema.
func Null() Schema { return Schema{typ: typeNull} }

// Array creates an array schema with the given item schema.
func Array(items Schema) Schema {
	return Schema{typ: arrayType{items: items}}
}

// Object creates an object schema. Additional properties are implicitly
// allowed (the JSON Schema default) and the field is omitted.
func Object(properties ...Property) Schema {
	return Schema{typ: objectType{
		properties: properties,
		additional: additionalProperties{kind: allowAny},
	}}
}

// Union creates a type union such as ["string", "null"]. Only the branch
// type names are kept, matching the Gleam builder. A nested union panics
// because, like the Gleam source, a union has no single type name.
func Union(schemas ...Schema) Schema {
	names := make([]string, len(schemas))
	for i, schema := range schemas {
		names[i] = typeName(schema.typ)
	}
	return Schema{typ: unionType{typeNames: names}}
}

// Description adds or replaces the schema node's description.
func (s Schema) Description(desc string) Schema {
	s.description = desc
	s.hasDesc = true
	return s
}

// Description adds or replaces the schema node's description.
func Description(s Schema, desc string) Schema { return s.Description(desc) }

// Enum restricts values to a fixed set of JSON values.
func (s Schema) Enum(values ...any) Schema {
	return s.withConstraint(enumConstraint{values: values})
}

// Enum restricts values to a fixed set of JSON values.
func Enum(s Schema, values ...any) Schema { return s.Enum(values...) }

// EnumStrings restricts values to a fixed set of strings.
func (s Schema) EnumStrings(values ...string) Schema {
	converted := make([]any, len(values))
	for i, value := range values {
		converted[i] = value
	}
	return s.Enum(converted...)
}

// EnumStrings restricts values to a fixed set of strings.
func EnumStrings(s Schema, values ...string) Schema { return s.EnumStrings(values...) }

// Pattern adds a regular-expression pattern constraint.
func (s Schema) Pattern(regex string) Schema {
	return s.withConstraint(patternConstraint{regex: regex})
}

// Pattern adds a regular-expression pattern constraint.
func Pattern(s Schema, regex string) Schema { return s.Pattern(regex) }

// MinimumInt adds an integer minimum bound. Integer bounds serialize as bare
// integers (never "1.0").
func (s Schema) MinimumInt(value int) Schema {
	return s.withConstraint(minimumConstraint{number: IntValue(value)})
}

// MinimumInt adds an integer minimum bound.
func MinimumInt(s Schema, value int) Schema { return s.MinimumInt(value) }

// MinimumFloat adds a float minimum bound.
func (s Schema) MinimumFloat(value float64) Schema {
	return s.withConstraint(minimumConstraint{number: FloatValue(value)})
}

// MinimumFloat adds a float minimum bound.
func MinimumFloat(s Schema, value float64) Schema { return s.MinimumFloat(value) }

// MaximumInt adds an integer maximum bound.
func (s Schema) MaximumInt(value int) Schema {
	return s.withConstraint(maximumConstraint{number: IntValue(value)})
}

// MaximumInt adds an integer maximum bound.
func MaximumInt(s Schema, value int) Schema { return s.MaximumInt(value) }

// MaximumFloat adds a float maximum bound.
func (s Schema) MaximumFloat(value float64) Schema {
	return s.withConstraint(maximumConstraint{number: FloatValue(value)})
}

// MaximumFloat adds a float maximum bound.
func MaximumFloat(s Schema, value float64) Schema { return s.MaximumFloat(value) }

// MinItems adds a minimum-length constraint for arrays.
func (s Schema) MinItems(count int) Schema {
	return s.withConstraint(minItemsConstraint{count: count})
}

// MinItems adds a minimum-length constraint for arrays.
func MinItems(s Schema, count int) Schema { return s.MinItems(count) }

// MaxItems adds a maximum-length constraint for arrays.
func (s Schema) MaxItems(count int) Schema {
	return s.withConstraint(maxItemsConstraint{count: count})
}

// MaxItems adds a maximum-length constraint for arrays.
func MaxItems(s Schema, count int) Schema { return s.MaxItems(count) }

// AllowAdditionalProps explicitly emits "additionalProperties": true.
func (s Schema) AllowAdditionalProps() Schema {
	return s.setAdditional(additionalProperties{kind: allowExplicit})
}

// AllowAdditionalProps explicitly emits "additionalProperties": true.
func AllowAdditionalProps(s Schema) Schema { return s.AllowAdditionalProps() }

// DisallowAdditionalProps emits "additionalProperties": false.
func (s Schema) DisallowAdditionalProps() Schema {
	return s.setAdditional(additionalProperties{kind: disallow})
}

// DisallowAdditionalProps emits "additionalProperties": false.
func DisallowAdditionalProps(s Schema) Schema { return s.DisallowAdditionalProps() }

// ConstrainAdditionalProps makes additional properties conform to a schema.
func (s Schema) ConstrainAdditionalProps(additional Schema) Schema {
	return s.setAdditional(additionalProperties{kind: withSchema, schema: additional})
}

// ConstrainAdditionalProps makes additional properties conform to a schema.
func ConstrainAdditionalProps(s Schema, additional Schema) Schema {
	return s.ConstrainAdditionalProps(additional)
}

func (s Schema) withConstraint(constraint Constraint) Schema {
	// Copy before appending so branching from a shared base schema cannot
	// mutate the base's backing array.
	constraints := make([]Constraint, len(s.constraints), len(s.constraints)+1)
	copy(constraints, s.constraints)
	s.constraints = append(constraints, constraint)
	return s
}

func (s Schema) setAdditional(additional additionalProperties) Schema {
	object, ok := s.typ.(objectType)
	if !ok {
		// The Gleam setter is a no-op on non-object schemas.
		return s
	}
	object.additional = additional
	s.typ = object
	return s
}

// typeName maps a schema type to its JSON Schema type string. Union types
// have no single name, exactly as in the Gleam source.
func typeName(typ schemaType) string {
	switch typed := typ.(type) {
	case scalarType:
		return string(typed)
	case objectType:
		return "object"
	case arrayType:
		return "array"
	case unionType:
		panic("jsonschema: union types have no single type name")
	default:
		panic("jsonschema: unknown schema type")
	}
}

// Constraint is one applied constraint. The concrete implementations are
// unexported; construct them through the Schema methods or the package-level
// helpers.
type Constraint interface {
	isConstraint()
}

type enumConstraint struct {
	values []any
}

func (enumConstraint) isConstraint() {}

type patternConstraint struct {
	regex string
}

func (patternConstraint) isConstraint() {}

type minimumConstraint struct {
	number Number
}

func (minimumConstraint) isConstraint() {}

type maximumConstraint struct {
	number Number
}

func (maximumConstraint) isConstraint() {}

type minItemsConstraint struct {
	count int
}

func (minItemsConstraint) isConstraint() {}

type maxItemsConstraint struct {
	count int
}

func (maxItemsConstraint) isConstraint() {}

// Number is a numeric constraint bound. It keeps integer and float bounds
// distinct so integers never serialize with a decimal point.
type Number struct {
	isInt  bool
	intVal int
	float  float64
}

// IntValue creates an integer bound.
func IntValue(value int) Number { return Number{isInt: true, intVal: value} }

// FloatValue creates a float bound.
func FloatValue(value float64) Number { return Number{float: value} }

// Marshal returns the compact JSON encoding of a schema with HTML escaping
// disabled, matching the Gleam json.to_string output used to build upstream
// request bodies.
func Marshal(s Schema) ([]byte, error) {
	return s.appendJSON(nil)
}

// MarshalJSON implements json.Marshaler. Note that encoding/json's outer
// encoder can still apply HTML escaping unless SetEscapeHTML(false) is set;
// callers building upstream request bytes must disable it.
func (s Schema) MarshalJSON() ([]byte, error) {
	return Marshal(s)
}

func (s Schema) appendJSON(dst []byte) ([]byte, error) {
	var err error
	dst = append(dst, '{')
	first := true
	if s.hasDesc {
		dst = append(dst, `"description":`...)
		dst = appendJSONString(dst, s.description)
		first = false
	}
	for _, constraint := range s.constraints {
		if !first {
			dst = append(dst, ',')
		}
		first = false
		dst, err = appendConstraint(dst, constraint)
		if err != nil {
			return nil, err
		}
	}
	if !first {
		dst = append(dst, ',')
	}
	dst, err = appendTypeFields(dst, s.typ)
	if err != nil {
		return nil, err
	}
	dst = append(dst, '}')
	return dst, nil
}

func appendTypeFields(dst []byte, typ schemaType) ([]byte, error) {
	switch typed := typ.(type) {
	case scalarType:
		dst = append(dst, `"type":`...)
		dst = appendJSONString(dst, string(typed))
		return dst, nil
	case arrayType:
		dst = append(dst, `"type":"array","items":`...)
		return typed.items.appendJSON(dst)
	case objectType:
		dst = append(dst, `"type":"object","properties":`...)
		dst = append(dst, '{')
		for i, property := range typed.properties {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendJSONString(dst, property.Name)
			dst = append(dst, ':')
			var err error
			dst, err = property.Schema.appendJSON(dst)
			if err != nil {
				return nil, err
			}
		}
		dst = append(dst, `},"required":[`...)
		first := true
		for _, property := range typed.properties {
			if !property.Required {
				continue
			}
			if !first {
				dst = append(dst, ',')
			}
			first = false
			dst = appendJSONString(dst, property.Name)
		}
		dst = append(dst, ']')
		return appendAdditionalProperties(dst, typed.additional)
	case unionType:
		dst = append(dst, `"type":[`...)
		for i, name := range typed.typeNames {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendJSONString(dst, name)
		}
		dst = append(dst, ']')
		return dst, nil
	default:
		return nil, &json.UnsupportedTypeError{Type: nil}
	}
}

func appendAdditionalProperties(dst []byte, additional additionalProperties) ([]byte, error) {
	switch additional.kind {
	case allowAny:
		return dst, nil
	case allowExplicit:
		return append(dst, `,"additionalProperties":true`...), nil
	case disallow:
		return append(dst, `,"additionalProperties":false`...), nil
	case withSchema:
		dst = append(dst, `,"additionalProperties":`...)
		return additional.schema.appendJSON(dst)
	default:
		return dst, nil
	}
}

func appendConstraint(dst []byte, constraint Constraint) ([]byte, error) {
	switch typed := constraint.(type) {
	case enumConstraint:
		dst = append(dst, `"enum":[`...)
		for i, value := range typed.values {
			if i > 0 {
				dst = append(dst, ',')
			}
			var err error
			dst, err = appendJSONValue(dst, value)
			if err != nil {
				return nil, err
			}
		}
		dst = append(dst, ']')
		return dst, nil
	case patternConstraint:
		dst = append(dst, `"pattern":`...)
		dst = appendJSONString(dst, typed.regex)
		return dst, nil
	case minimumConstraint:
		dst = append(dst, `"minimum":`...)
		return appendNumber(dst, typed.number), nil
	case maximumConstraint:
		dst = append(dst, `"maximum":`...)
		return appendNumber(dst, typed.number), nil
	case minItemsConstraint:
		dst = append(dst, `"minItems":`...)
		dst = strconv.AppendInt(dst, int64(typed.count), 10)
		return dst, nil
	case maxItemsConstraint:
		dst = append(dst, `"maxItems":`...)
		dst = strconv.AppendInt(dst, int64(typed.count), 10)
		return dst, nil
	default:
		return nil, &json.UnsupportedTypeError{Type: nil}
	}
}

func appendNumber(dst []byte, number Number) []byte {
	if number.isInt {
		return strconv.AppendInt(dst, int64(number.intVal), 10)
	}
	return appendFloat(dst, number.float)
}

// appendFloat mirrors encoding/json's float formatting so float bounds look
// like every other JSON number goatuin emits.
func appendFloat(dst []byte, value float64) []byte {
	format := byte('f')
	abs := value
	if abs < 0 {
		abs = -abs
	}
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	dst = strconv.AppendFloat(dst, value, format, -1, 64)
	if format == 'e' {
		// clean up e-09 to e-9, as encoding/json does
		n := len(dst)
		if n >= 4 && dst[n-4] == 'e' && dst[n-3] == '-' && dst[n-2] == '0' {
			dst[n-2] = dst[n-1]
			dst = dst[:n-1]
		}
	}
	return dst
}

func appendJSONValue(dst []byte, value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	encoded := buf.Bytes()
	// Encoder.Encode terminates with a newline.
	return append(dst, encoded[:len(encoded)-1]...), nil
}

func appendJSONString(dst []byte, value string) []byte {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		// Encoding a string cannot fail.
		panic(err)
	}
	encoded := buf.Bytes()
	return append(dst, encoded[:len(encoded)-1]...)
}
