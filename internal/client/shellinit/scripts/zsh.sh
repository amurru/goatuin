# zle reset-prompt anchors the repaint at the cursor row: a multi-line
# prompt grows *upward*, overwriting whatever the inline TUI left on the
# rows above. Pad with prompt-height - 1 newlines first so the repaint
# lands on blank rows below the conversation instead.
_atuin_ai_reset_prompt() {
    local -a _prompt_lines=("${(@f)${(%%)PROMPT}}")
    local -i _pad=$(( ${#_prompt_lines} - 1 ))
    (( _pad > 0 )) && printf '\n%.0s' {1..$_pad} >/dev/tty
    zle reset-prompt
}

# Question mark at start of line - natural language mode.
# Named with 'self-' prefix so bracketed-paste-magic activates it during
# paste, allowing url-quote-magic to escape ? in pasted URLs via self-insert.
self-atuin-ai-question-mark() {
    # If buffer is empty or just contains '?', trigger natural language mode
    if [[ -z "$BUFFER" || "$BUFFER" == "?" ]]; then
        BUFFER=""
        # Close the semantic prompt zone (OSC 133 C, "command output
        # starts") before handing the terminal to the TUI. Without it,
        # terminals with shell integration (Ghostty) believe we are
        # still at the prompt, and their resize-time prompt reflow
        # erases everything below the prompt mark - including the
        # conversation the TUI printed.
        printf '\033]133;C\007' > /dev/tty
        local output
        if ! output=$(ATUIN_SHELL=zsh atuin-ai inline --hook 3>&1 1>&2 2>&3); then
            [[ -n $output ]] && print -r -- "$output" >/dev/tty
            _atuin_ai_reset_prompt
        elif [[ $output == __atuin_ai_print__:* ]]; then
            echo "${output#__atuin_ai_print__:}"
            _atuin_ai_reset_prompt
        elif [[ $output == __atuin_ai_cancel__ ]]; then
            _atuin_ai_reset_prompt
        elif [[ $output == __atuin_ai_execute__:* ]]; then
            RBUFFER=""
            LBUFFER=${output#__atuin_ai_execute__:}
            _atuin_ai_reset_prompt
            zle accept-line
        elif [[ $output == __atuin_ai_insert__:* ]]; then
            RBUFFER=""
            LBUFFER=${output#__atuin_ai_insert__:}
            _atuin_ai_reset_prompt
        elif [[ -n $output ]]; then
            RBUFFER=""
            LBUFFER=$output
            _atuin_ai_reset_prompt
        else
            _atuin_ai_reset_prompt
        fi
    else
        zle self-insert
    fi
}

# Set up keybindings
zle -N self-atuin-ai-question-mark
bindkey '?' self-atuin-ai-question-mark # Question mark
