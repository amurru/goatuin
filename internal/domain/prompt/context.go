package prompt

// DecodeContext ports the reference controller's lenient request-context
// decoder. It is the single request-context decoder in the tree: both the chat
// controller (P1-05) and `goatuin -dump-prompt` call it.
//
// The reference treats context as advisory, never a reason to reject a
// request (http/controller.gleam context_decoder/0):
//
//   - an absent, null, or non-map value decays to the empty context;
//   - a field whose value is not a string decays to absent (nil);
//   - keys the prompt does not read (for example "path" or
//     "installed_commands") are ignored;
//   - an empty string stays present: it is a value, not an absent field.
func DecodeContext(raw any) Context {
	object, ok := raw.(map[string]any)
	if !ok {
		return EmptyContext()
	}
	return Context{
		OS:                lenientContextField(object, "os"),
		Distro:            lenientContextField(object, "distro"),
		Shell:             lenientContextField(object, "shell"),
		PreferredLanguage: lenientContextField(object, "preferred_language"),
		PWD:               lenientContextField(object, "pwd"),
		LastCommand:       lenientContextField(object, "last_command"),
	}
}

// lenientContextField mirrors lenient_context_field/3: a missing or non-string
// value is absent.
func lenientContextField(object map[string]any, key string) *string {
	value, ok := object[key].(string)
	if !ok {
		return nil
	}
	return &value
}
