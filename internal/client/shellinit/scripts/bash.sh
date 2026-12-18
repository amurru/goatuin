# Question mark at start of line - natural language mode
_atuin_ai_question_mark() {
	# If buffer is empty or just contains '?', trigger natural language mode
	if [[ -z "$READLINE_LINE" || "$READLINE_LINE" == "?" ]]; then
		READLINE_LINE=""
		READLINE_POINT=0

		# Close the semantic prompt zone (OSC 133 C) so terminals with
		# shell integration don't erase the TUI's output during their
		# resize-time prompt reflow.
		printf '\033]133;C\007' >/dev/tty
		local output
		if ! output=$(ATUIN_SHELL=bash atuin-ai inline --hook 3>&1 1>&2 2>&3); then
			[[ $output ]] && printf '%s\n' "$output" >&2
			__atuin_insert_line ""
		elif [[ $output == __atuin_ai_print__:* ]]; then
			echo "${output#__atuin_ai_print__:}"
			__atuin_insert_line ""
		elif [[ $output == __atuin_ai_cancel__ ]]; then
			__atuin_insert_line ""
		elif [[ $output == __atuin_ai_execute__:* ]]; then
			__atuin_accept_line "${output#__atuin_ai_execute__:}"
		elif [[ $output == __atuin_ai_insert__:* ]]; then
			# Insert the command for editing
			__atuin_insert_line "${output#__atuin_ai_insert__:}"
		elif [[ -n $output ]]; then
			# Default: insert for editing
			__atuin_insert_line "$output"
		fi
	else
		# Not at empty prompt, just insert the question mark
		READLINE_LINE="${READLINE_LINE:0:READLINE_POINT}?${READLINE_LINE:READLINE_POINT}"
		((READLINE_POINT++))
	fi
}

# We only set up keybinding in Bash >= 4.0.  Bash < 4.0 does not provide
# READLINE_LINE, so if bound, it would always start an AI session regardless of
# the contents of the line buffer. This means that it would make impossible
# to input "?" in Bash 3.2.
#
# The widget is built on helpers that `atuin init bash` defines.
if ! declare -F atuin-bind >/dev/null; then
	echo 'atuin-ai: evaluate `atuin init bash` before `atuin-ai init bash`' >&2
elif ((BASH_VERSINFO[0] >= 4)) || [[ ${BLE_VERSION-} ]]; then
	atuin-bind '?' _atuin_ai_question_mark
fi
