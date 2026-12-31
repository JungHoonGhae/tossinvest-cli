package privacy

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

const maxServerMessageRunes = 120

var (
	serverErrorCode = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)
	requestID       = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	hasLetter       = regexp.MustCompile(`[A-Za-z]`) // digits alone could be an account number
	longDigits      = regexp.MustCompile(`\d{7,}`)
)

// ServerError picks only the error code, a short message, and the request id out
// of an error body. The body itself may hold account data, so anything outside those
// fields is dropped and identifier-like text in the message is masked.
func ServerError(body string) string {
	var fields map[string]any
	if json.Unmarshal([]byte(body), &fields) != nil {
		return ""
	}
	message, _ := fields["message"].(string)
	switch nested := fields["error"].(type) {
	case map[string]any:
		fields = nested
		message, _ = nested["message"].(string)
	case string:
		if message == "" {
			message = nested
			if detail, _ := fields["error_description"].(string); detail != "" { // OAuth
				message += ": " + detail
			}
		}
	}

	code, _ := fields["code"].(string)
	if !serverErrorCode.MatchString(code) || longDigits.MatchString(code) {
		code = ""
	}
	message = ServerMessage(message)
	summary := code + message
	if code != "" && message != "" {
		summary = code + ": " + message
	}
	// Toss support asks for this id, so it is shown whole.
	if id, _ := fields["requestId"].(string); requestID.MatchString(id) && hasLetter.MatchString(id) {
		summary = strings.TrimSpace(summary + " [requestId: " + id + "]")
	}
	return summary
}

// ServerMessage makes one sentence from the server safe to print: identifiers are
// masked, control characters and line breaks become spaces, and it is kept short.
func ServerMessage(message string) string {
	message = strings.TrimSpace(message)
	if strings.HasPrefix(message, "{") || strings.HasPrefix(message, "[{") || strings.HasPrefix(message, "<") {
		return "" // an embedded payload, not a sentence
	}
	message = Text(message)
	message = strings.Join(strings.FieldsFunc(message, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r)
	}), " ")
	if runes := []rune(message); len(runes) > maxServerMessageRunes {
		message = string(runes[:maxServerMessageRunes]) + "…"
	}
	return message
}
