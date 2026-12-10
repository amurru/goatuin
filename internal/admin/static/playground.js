// Chat playground client (P3-09).
//
// EventSource cannot POST, so a turn is sent with fetch() and the response body
// is read as an SSE stream through ReadableStream. The frames are the CLI's own
// wire vocabulary: status -> spinner state, text -> markdown-ish text,
// tool_call/tool_result -> read-only cards (suggest_command shows the command,
// description, confidence and danger), done -> terminal state, error -> banner.
//
// Everything that originates from the model or a tool is untrusted: text is
// HTML-escaped before the small markdown subset is applied, and cards are built
// with textContent. The page carries no inline script (CSP 'self' only).
(() => {
  "use strict";

  const form = document.querySelector("[data-playground-form]");
  if (!form) {
    return;
  }

  const endpoint = form.getAttribute("data-endpoint");
  const csrfInput = form.querySelector("input[name='csrf_token']");
  const conversationInput = form.querySelector("input[name='conversation_id']");
  const messageInput = form.querySelector("textarea[name='message']");
  const modelSelect = form.querySelector("select[name='model']");
  const sendButton = form.querySelector("button[type='submit']");
  const transcript = document.querySelector("[data-playground-transcript]");
  const statusLine = document.querySelector("[data-playground-status]");
  const banner = document.querySelector("[data-playground-banner]");

  const spinnerFrames = ["|", "/", "-", "\\"];
  let spinnerTimer = null;
  let pendingText = null;
  let pendingTextContent = "";

  function setStatus(label) {
    stopSpinner();
    let frame = 0;
    statusLine.textContent = spinnerFrames[frame] + " " + label;
    spinnerTimer = window.setInterval(() => {
      frame = (frame + 1) % spinnerFrames.length;
      statusLine.textContent = spinnerFrames[frame] + " " + label;
    }, 250);
  }

  function stopStatus(label) {
    stopSpinner();
    statusLine.textContent = label;
  }

  function stopSpinner() {
    if (spinnerTimer !== null) {
      window.clearInterval(spinnerTimer);
      spinnerTimer = null;
    }
  }

  function showBanner(message) {
    banner.textContent = "";
    const box = document.createElement("div");
    box.className = "card error";
    box.textContent = message;
    banner.appendChild(box);
  }

  function clearBanner() {
    banner.textContent = "";
  }

  // escapeHTML neutralizes the five markup-relevant characters. The markdown
  // subset below is applied only after this, so it can never introduce
  // attacker-controlled markup.
  function escapeHTML(text) {
    return text.replace(/[&<>"']/g, (character) => {
      switch (character) {
        case "&": return "&amp;";
        case "<": return "&lt;";
        case ">": return "&gt;";
        case '"': return "&quot;";
        default: return "&#39;";
      }
    });
  }

  // renderMarkdown is a deliberately small subset (fenced/inline code, bold,
  // ATX headings). Input is raw model text; the output is safe because the
  // escape happens first and the replacements only add fixed tags.
  function renderMarkdown(text) {
    let html = escapeHTML(text);
    const fences = [];
    html = html.replace(/```[^\n]*\n([\s\S]*?)```/g, (_, code) => {
      fences.push(code);
      return "\u0000fence" + (fences.length - 1) + "\u0000";
    });
    html = html.replace(/`([^`\n]+)`/g, "<code>$1</code>");
    html = html.replace(/\*\*([^*\n]+)\*\*/g, "<strong>$1</strong>");
    html = html.replace(/^#{1,3} (.*)$/gm, "<strong>$1</strong>");
    html = html.replace(/\u0000fence(\d+)\u0000/g, (_, index) => {
      return "<pre><code>" + fences[Number(index)] + "</code></pre>";
    });
    return html;
  }

  function scrollTranscript() {
    transcript.scrollTop = transcript.scrollHeight;
  }

  function appendUserMessage(text) {
    const article = document.createElement("article");
    article.className = "message";
    const heading = document.createElement("h3");
    heading.textContent = "user";
    const body = document.createElement("pre");
    body.textContent = text;
    article.appendChild(heading);
    article.appendChild(body);
    transcript.appendChild(article);
    scrollTranscript();
  }

  function appendText(chunk) {
    if (!pendingText) {
      pendingText = document.createElement("pre");
      pendingText.className = "message";
      transcript.appendChild(pendingText);
    }
    pendingTextContent += chunk;
    pendingText.innerHTML = renderMarkdown(pendingTextContent);
    scrollTranscript();
  }

  function finishText() {
    pendingText = null;
    pendingTextContent = "";
  }

  function toolCard(name, input) {
    const card = document.createElement("article");
    card.className = "card message";

    const heading = document.createElement("h3");
    heading.textContent = "tool call: " + name;
    card.appendChild(heading);

    if (name === "suggest_command" && input && typeof input === "object") {
      const command = document.createElement("pre");
      command.textContent = "$ " + (input.command || "(no command)");
      card.appendChild(command);

      if (input.description) {
        const description = document.createElement("p");
        description.textContent = input.description;
        card.appendChild(description);
      }

      const meta = document.createElement("p");
      meta.className = "muted";
      meta.textContent = "confidence: " + (input.confidence || "-") + " - danger: " + (input.danger || "-");
      card.appendChild(meta);

      if (input.danger === "high") {
        meta.className = "error";
      }
      if (input.danger_notes) {
        const notes = document.createElement("p");
        notes.className = String(input.danger_notes).indexOf("[Server Warning]") >= 0 ? "error" : "muted";
        notes.textContent = input.danger_notes;
        card.appendChild(notes);
      }
      return card;
    }

    const body = document.createElement("pre");
    body.textContent = input === undefined ? "" : JSON.stringify(input, null, 2);
    card.appendChild(body);
    return card;
  }

  function toolResultCard(data) {
    const card = document.createElement("article");
    card.className = "card message";

    const heading = document.createElement("h3");
    heading.textContent = "tool result" + (data.is_error ? " (error)" : "");
    if (data.is_error) {
      heading.className = "error";
    }
    card.appendChild(heading);

    const body = document.createElement("pre");
    body.textContent = data.content || "";
    card.appendChild(body);
    return card;
  }

  function handleEvent(type, data) {
    switch (type) {
      case "status":
        setStatus(data.state || "working");
        break;
      case "text":
        appendText(data.content || "");
        break;
      case "tool_call":
        finishText();
        transcript.appendChild(toolCard(data.name, data.input));
        scrollTranscript();
        break;
      case "tool_result":
        transcript.appendChild(toolResultCard(data));
        scrollTranscript();
        break;
      case "done":
        finishText();
        stopStatus("Done.");
        break;
      case "error":
        finishText();
        stopStatus("Error.");
        showBanner(data.message || "The turn failed.");
        break;
      default:
        break;
    }
  }

  function dispatchFrame(frame) {
    let type = "message";
    const dataLines = [];
    for (const line of frame.split("\n")) {
      if (line.startsWith("event: ")) {
        type = line.slice("event: ".length).trim();
      } else if (line.startsWith("data: ")) {
        dataLines.push(line.slice("data: ".length));
      }
    }
    if (dataLines.length === 0) {
      // Comment frame (keepalive).
      return;
    }
    let data;
    try {
      data = JSON.parse(dataLines.join("\n"));
    } catch (error) {
      return;
    }
    handleEvent(type, data);
  }

  async function readStream(reader) {
    const decoder = new TextDecoder();
    let buffer = "";
    for (;;) {
      const { value, done } = await reader.read();
      if (done) {
        break;
      }
      buffer += decoder.decode(value, { stream: true });
      let boundary;
      while ((boundary = buffer.indexOf("\n\n")) >= 0) {
        const frame = buffer.slice(0, boundary);
        buffer = buffer.slice(boundary + 2);
        dispatchFrame(frame);
      }
    }
    buffer += decoder.decode();
    if (buffer.trim() !== "") {
      dispatchFrame(buffer);
    }
  }

  async function send(message) {
    clearBanner();
    appendUserMessage(message);
    messageInput.value = "";
    sendButton.disabled = true;
    finishText();
    setStatus("sending");

    const body = new URLSearchParams();
    body.set("csrf_token", csrfInput.value);
    body.set("conversation_id", conversationInput.value);
    body.set("model", modelSelect.value);
    body.set("message", message);

    try {
      const response = await fetch(endpoint, {
        method: "POST",
        credentials: "same-origin",
        headers: {
          "Accept": "text/event-stream",
          "Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
        },
        body: body.toString(),
      });

      // The server creates the conversation on the first turn; remember it so
      // the next send resumes it (and a reload reopens it).
      const conversationID = response.headers.get("X-Playground-Conversation-ID");
      if (conversationID) {
        conversationInput.value = conversationID;
        const url = new URL(window.location.href);
        url.searchParams.set("conversation", conversationID);
        window.history.replaceState(null, "", url.toString());
      }
      const conversationTitle = response.headers.get("X-Playground-Conversation-Title");
      const titleHeading = document.querySelector("[data-playground-title]");
      if (conversationTitle && titleHeading) {
        try {
          titleHeading.textContent = decodeURIComponent(conversationTitle.replace(/\+/g, " "));
        } catch (error) {
          titleHeading.textContent = conversationTitle;
        }
      }

      const contentType = response.headers.get("Content-Type") || "";
      if (!response.ok || contentType.indexOf("text/event-stream") !== 0) {
        const text = await response.text();
        let message = "Request failed (" + response.status + ").";
        try {
          const parsed = JSON.parse(text);
          message = parsed.message || parsed.error || message;
        } catch (error) {
          // A styled HTML error page: keep the generic message, never inject it.
        }
        showBanner(message);
        stopStatus("Error.");
        return;
      }

      await readStream(response.body.getReader());
    } catch (error) {
      showBanner("The connection failed: " + (error && error.message ? error.message : "network error"));
      stopStatus("Error.");
    } finally {
      sendButton.disabled = false;
      messageInput.focus();
    }
  }

  form.addEventListener("submit", (event) => {
    event.preventDefault();
    if (sendButton.disabled) {
      return;
    }
    const message = messageInput.value.trim();
    if (!message) {
      return;
    }
    send(message);
  });
})();
