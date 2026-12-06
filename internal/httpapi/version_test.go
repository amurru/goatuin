package httpapi

import "testing"

func TestClientVersion(t *testing.T) {
	cases := []struct {
		name      string
		userAgent string
		want      *string
	}{
		{
			name:      "atuin and atuin-ai",
			userAgent: "atuin/18.24.8 atuin-ai/0.4.0",
			want:      stringPointer("18.24.8"),
		},
		{
			name:      "atuin alone",
			userAgent: "atuin/18.24.8",
			want:      stringPointer("18.24.8"),
		},
		{
			name:      "marker with an empty token",
			userAgent: "atuin/",
		},
		{
			name:      "marker with only a space",
			userAgent: "atuin/ ",
		},
		{
			name:      "no marker",
			userAgent: "somethingelse/1.0",
		},
		{
			name:      "empty header",
			userAgent: "",
		},
		{
			name:      "non-marker prefix",
			userAgent: "atuin-ai/0.4.0",
		},
		{
			name:      "tab is not a delimiter",
			userAgent: "client atuin/0.19.0\tother/1.0",
			want:      stringPointer("0.19.0\tother/1.0"),
		},
		{
			name:      "newline is not a delimiter",
			userAgent: "atuin/18.24.8\n",
			want:      stringPointer("18.24.8\n"),
		},
		{
			name:      "space is the delimiter",
			userAgent: "atuin/18.24.8 atuin-ai/0.4.0",
			want:      stringPointer("18.24.8"),
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := ClientVersion(testCase.userAgent)
			if !equalStringPointers(got, testCase.want) {
				t.Fatalf("ClientVersion(%q) = %v, want %v", testCase.userAgent, value(got), value(testCase.want))
			}
		})
	}
}

func stringPointer(value string) *string {
	return &value
}

func value(pointer *string) string {
	if pointer == nil {
		return "<nil>"
	}
	return *pointer
}

func equalStringPointers(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}
