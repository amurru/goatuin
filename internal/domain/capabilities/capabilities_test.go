package capabilities

import (
	"reflect"
	"testing"
)

// Mirrors domain/capabilities_test.gleam::from_list_enables_recognized_test.
func TestFromListEnablesRecognized(t *testing.T) {
	caps := FromList([]string{"client_v1_read_file", "client_v1_atuin_history"})

	if !caps.ReadFile {
		t.Error("read_file = false, want true")
	}
	if !caps.AtuinHistory {
		t.Error("atuin_history = false, want true")
	}
	if caps.ExecuteShellCommand {
		t.Error("execute_shell_command = true, want false")
	}
	if caps.WriteFile {
		t.Error("write_file = true, want false")
	}
	if caps.Invocations {
		t.Error("invocations = true, want false")
	}
}

// Mirrors domain/capabilities_test.gleam::from_list_drops_unknown_test.
func TestFromListDropsUnknown(t *testing.T) {
	caps := FromList([]string{"client_v1_read_file", "bogus_capability"})

	want := Capabilities{ReadFile: true}
	if caps != want {
		t.Errorf("Capabilities = %+v, want %+v", caps, want)
	}
}

// Mirrors domain/capabilities_test.gleam::from_list_trims_whitespace_test.
func TestFromListTrimsWhitespace(t *testing.T) {
	caps := FromList([]string{"  client_v1_read_file  "})

	if !caps.ReadFile {
		t.Error("read_file = false, want true")
	}
}

// Acceptance: FromList([" client_v1_read_file ", "nonsense"]) enables only
// read_file.
func TestFromListTrimsAndDropsInOnePass(t *testing.T) {
	caps := FromList([]string{" client_v1_read_file ", "nonsense"})

	want := Capabilities{ReadFile: true}
	if caps != want {
		t.Errorf("Capabilities = %+v, want %+v", caps, want)
	}
}

// Mirrors domain/capabilities_test.gleam::to_list_empty_for_all_false_test.
func TestToListEmptyForAllFalse(t *testing.T) {
	if got := ToList(New()); len(got) != 0 {
		t.Errorf("ToList(New()) = %v, want empty", got)
	}
}

// Mirrors domain/capabilities_test.gleam::to_list_sorted_wire_strings_test.
func TestToListSortedWireStrings(t *testing.T) {
	caps := FromList([]string{"client_v1_read_file", "client_v1_atuin_history"})

	want := []string{"client_v1_atuin_history", "client_v1_read_file"}
	if got := ToList(caps); !reflect.DeepEqual(got, want) {
		t.Errorf("ToList = %v, want %v", got, want)
	}
}

// Acceptance: ToList for all-enabled equals the eight strings in the exact
// Gleam order.
func TestToListAllEnabledFixedOrder(t *testing.T) {
	caps := Capabilities{
		ReadFile:            true,
		EditFile:            true,
		WriteFile:           true,
		ExecuteShellCommand: true,
		AtuinHistory:        true,
		AtuinOutput:         true,
		Invocations:         true,
		LoadSkill:           true,
	}

	want := []string{
		"client_invocations",
		"client_v1_atuin_history",
		"client_v1_atuin_output",
		"client_v1_edit_file",
		"client_v1_execute_shell_command",
		"client_v1_load_skill",
		"client_v1_read_file",
		"client_v1_write_file",
	}
	if got := ToList(caps); !reflect.DeepEqual(got, want) {
		t.Errorf("ToList = %v, want %v", got, want)
	}
}

// Mirrors domain/capabilities_test.gleam::roundtrip_test.
func TestRoundtrip(t *testing.T) {
	input := []string{
		"client_invocations",
		"client_v1_atuin_history",
		"client_v1_atuin_output",
		"client_v1_edit_file",
		"client_v1_execute_shell_command",
		"client_v1_load_skill",
		"client_v1_read_file",
		"client_v1_write_file",
	}

	if got := ToList(FromList(input)); !reflect.DeepEqual(got, input) {
		t.Errorf("roundtrip = %v, want %v", got, input)
	}
}

// Acceptance: roundtrip for every subset shape.
func TestRoundtripAllSubsets(t *testing.T) {
	all := []string{
		"client_invocations",
		"client_v1_atuin_history",
		"client_v1_atuin_output",
		"client_v1_edit_file",
		"client_v1_execute_shell_command",
		"client_v1_load_skill",
		"client_v1_read_file",
		"client_v1_write_file",
	}

	// Every subset of the eight wire strings must survive FromList -> ToList
	// unchanged (in sorted order).
	seen := make(map[Capabilities]bool)
	for mask := 0; mask < 1<<uint(len(all)); mask++ {
		subset := make([]string, 0, len(all))
		for i, wire := range all {
			if mask&(1<<uint(i)) != 0 {
				subset = append(subset, wire)
			}
		}

		caps := FromList(subset)
		if seen[caps] {
			t.Fatalf("subset %v collided with a previous capability set", subset)
		}
		seen[caps] = true

		if got := ToList(caps); !reflect.DeepEqual(got, subset) {
			t.Fatalf("roundtrip of %v = %v, want %v", subset, got, subset)
		}
	}
}

// Mirrors domain/capabilities_test.gleam::has_by_wire_string_test.
func TestHasByWireString(t *testing.T) {
	caps := FromList([]string{"client_v1_read_file"})

	if !Has(caps, "client_v1_read_file") {
		t.Error("Has(client_v1_read_file) = false, want true")
	}
	if Has(caps, "client_v1_edit_file") {
		t.Error("Has(client_v1_edit_file) = true, want false")
	}
	if Has(caps, "unknown_thing") {
		t.Error("Has(unknown_thing) = true, want false")
	}
}

// Acceptance: Has is exact-match and does not trim.
func TestHasExactNoTrim(t *testing.T) {
	caps := FromList([]string{"client_v1_read_file"})

	if Has(caps, " client_v1_read_file ") {
		t.Error("Has with surrounding whitespace = true, want false")
	}
}

// Mirrors domain/capabilities_test.gleam::merge_unions_test.
func TestMergeUnions(t *testing.T) {
	a := FromList([]string{"client_v1_read_file"})
	b := FromList([]string{"client_v1_edit_file"})
	merged := Merge(a, b)

	if !merged.ReadFile {
		t.Error("merged.read_file = false, want true")
	}
	if !merged.EditFile {
		t.Error("merged.edit_file = false, want true")
	}
	if merged.WriteFile {
		t.Error("merged.write_file = true, want false")
	}
}
