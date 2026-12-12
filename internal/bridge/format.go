package bridge

import (
	"fmt"
	"html"
	"strings"
)

func formatTelegramHTML(body string, senderName string, isDM bool, isSelf bool, isEmote bool) string {
	escaped := html.EscapeString(body)
	if isEmote {
		if isSelf {
			return fmt.Sprintf("<i>* [You] %s</i>", escaped)
		}
		if !isDM && senderName != "" {
			return fmt.Sprintf("<i>* %s %s</i>", html.EscapeString(senderName), escaped)
		}
		return fmt.Sprintf("<i>* %s</i>", escaped)
	}
	if isSelf {
		return fmt.Sprintf("<b>[You]</b> %s", escaped)
	}
	if !isDM && senderName != "" {
		return fmt.Sprintf("<b>%s</b>\n%s", html.EscapeString(senderName), escaped)
	}
	return escaped
}

func formatTopicTitle(name, fallbackID string, isDM bool) string {
	clean := strings.TrimSpace(name)
	if clean == "" {
		clean = fallbackID
	}
	if isDM && fallbackID != "" && !strings.Contains(clean, fallbackID) {
		title := fmt.Sprintf("%s (%s)", clean, fallbackID)
		if len([]rune(title)) <= 128 {
			return title
		}
	}
	runes := []rune(clean)
	if len(runes) > 128 {
		return string(runes[:128])
	}
	return clean
}

// stripMatrixReplyFallback removes the legacy "> <@user:hs> quoted\n\n" prefix
// that some Matrix clients prepend to replies.
func stripMatrixReplyFallback(body string) string {
	if !strings.HasPrefix(body, "> ") {
		return body
	}
	lines := strings.Split(body, "\n")
	i := 0
	for i < len(lines) && strings.HasPrefix(lines[i], ">") {
		i++
	}
	if i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	rest := strings.Join(lines[i:], "\n")
	if rest == "" {
		return body
	}
	return rest
}
