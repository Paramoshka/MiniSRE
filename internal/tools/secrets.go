package tools

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const maskedSecret = "[redacted]"

var (
	// The body stops at the first line that does not look like key data, so a key
	// without its END line does not hide the rest of the output.
	privateKeyBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----` +
		`(?:(?:\s|\\[rn])+(?:\d+[:-])?[ \t]*(?:Proc-Type:[^\r\n]*|DEK-Info:[^\r\n]*|[A-Za-z0-9+/=]+))*` +
		`(?:(?:\s|\\[rn])*(?:\d+[:-])?[ \t]*-----END [A-Z0-9 ]*PRIVATE KEY-----)?`)
	// A line range can return key data without its header. Certificates match too.
	base64Block = regexp.MustCompile(`(?m)(?:^[ \t]*(?:\d+[:-])?[ \t]*[A-Za-z0-9+/]{64,76}[ \t]*\r?(?:\n|$)){2,}` +
		`(?:^[ \t]*(?:\d+[:-])?[ \t]*[A-Za-z0-9+/]{4,76}={0,2}[ \t]*\r?$)?`)

	hexLines = regexp.MustCompile(`^(?:[ \t]*(?:\d+[:-])?[ \t]*[0-9A-Fa-f]+[ \t]*(?:\r?\n|$))+$`)

	// Without a scheme only a long single word is a credential; the rest is text.
	authorizationValue = regexp.MustCompile(`(?i)(authorization\\?["']?[ \t]*[:=][ \t]*\\?["']?)` +
		`(?:((?:basic|bearer|negotiate|apikey)[ \t]+)[^\s"'\\]+|(digest[ \t]+)[^\r\n]+|(token[ \t]+)?[^\s"'\\]{16,})`)
	bearerValue   = regexp.MustCompile(`(?i)\b(bearer[ \t]+)[A-Za-z0-9._~+/=-]{16,}`)
	urlPassword   = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s/:@"']*:)[^\s/"']+@`)
	redisPassword = regexp.MustCompile(`(?mi)^([ \t]*(?:\d+[:-])?[ \t]*#?[ \t]*requirepass[ \t]+)(?:"[^"\r\n]+"|[^\s"]\S*)`)
	secretFlag    = regexp.MustCompile(`(?i)((?:^|\s)--?[a-z0-9-]*(?:password|passwd|passphrase|token|secret|api-key)[ \t]+)[^\s-]\S*`)
	knownToken    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*` + // JWT
		`|\b(?:AKIA|ASIA)[A-Z0-9]{16}\b` +
		`|\bgh[opsur]_[A-Za-z0-9]{36,}|\bgithub_pat_[A-Za-z0-9_]{22,}|\bglpat-[A-Za-z0-9_-]{20,}` +
		`|\bxox[abeprs]-[A-Za-z0-9-]{10,}|\bsk-[A-Za-z0-9_-]{20,}`)

	// Candidates only: isSecretName decides by whole words.
	secretAssignment = regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:pass|pwd|secret|token|key|credential)[a-z0-9_.-]*)\\?["']?[ \t]*[:=][ \t]*`)
	// Kubernetes-style pairs: name: DB_PASSWORD, then value: ...
	namedValue   = regexp.MustCompile(`(?i)\bname["']?[ \t]*:[ \t]*["']?([a-z0-9_.-]+)["']?[ \t]*,?\s*(?:\d+[:-])?\s*["']?value["']?[ \t]*:[ \t]*`)
	failureText  = regexp.MustCompile(`(?i)\s.*\b(?:failed|failure|denied|invalid|incorrect|expired|rejected|required|mismatch|missing|wrong|error)\b|^\S*(?:failed|denied|invalid|incorrect|expired|rejected|required|mismatch|missing|wrong|error)\S*\s`)
	counterValue = regexp.MustCompile(`^\d{1,4}(?:[\s,;]|$)`)

	quotedValue   = regexp.MustCompile(`^(?:\\"(?:[^"\\\r\n]|\\[^"\r\n])*\\"|"(?:[^"\\\r\n]|\\.)*"|'[^'\r\n]*')`)
	inlineValue   = regexp.MustCompile(`^(?:[^\s"'&\\]|\\[^nrt"'\s])+`)
	nameServices  = regexp.MustCompile(`^(?:files|compat|db|sss|systemd|ldap|winbind)(?:\s|$)`)
	settingPrefix = regexp.MustCompile(`^[ \t]*(?:\d+(?:[:-]|[ \t]))?[ \t]*(?:[#;][ \t]*)?(?:-[ \t]+)?(?:export[ \t]+)?["']?$`)
	emptyValue    = regexp.MustCompile(`(?i)^(?:null|nil|<nil>|none|true|false|~|[|>][+-]?|[{\[]|[{\[]["{\[].*|[^\w\s]{1,3}|\$\{\w+\}|\{\{.*\}\})[,;]?$`)
)

// MaskSecrets hides values that look like credentials. It recognizes common
// formats only and cannot guarantee that no secret remains.
func MaskSecrets(text string) string {
	text = privateKeyBlock.ReplaceAllString(text, "[redacted private key]")
	text = base64Block.ReplaceAllStringFunc(text, func(block string) string {
		if hexLines.MatchString(block) { // Checksums and container IDs.
			return block
		}
		return "[redacted base64 block]\n"
	})
	text = urlPassword.ReplaceAllString(text, "${1}"+maskedSecret+"@")
	text = authorizationValue.ReplaceAllString(text, "${1}${2}${3}${4}"+maskedSecret)
	text = bearerValue.ReplaceAllString(text, "${1}"+maskedSecret)
	text = knownToken.ReplaceAllString(text, maskedSecret)
	text = redisPassword.ReplaceAllString(text, "${1}"+maskedSecret)
	text = maskMatches(text, namedValue, func(name, _, _, rest string) (string, int) {
		return maskValue(name, rest, true)
	})
	text = maskMatches(text, secretAssignment, maskAssignment)
	return secretFlag.ReplaceAllString(text, "${1}"+maskedSecret)
}

// maskMatches passes each secret name matched by the pattern's first group to
// mask, with the line before it, its separator and the text after the match.
// mask returns a replacement and the number of bytes it replaces in that text.
func maskMatches(text string, pattern *regexp.Regexp, mask func(name, line, separator, rest string) (string, int)) string {
	var out strings.Builder
	for start := 0; ; {
		match := pattern.FindStringSubmatchIndex(text[start:])
		if match == nil {
			out.WriteString(text[start:])
			return out.String()
		}
		nameStart, nameEnd, valueStart := start+match[2], start+match[3], start+match[1]
		out.WriteString(text[start:valueStart])
		start = valueStart
		if name := text[nameStart:nameEnd]; isSecretName(name) {
			line := text[strings.LastIndexByte(text[:nameStart], '\n')+1 : nameStart]
			masked, length := mask(name, line, text[nameEnd:valueStart], text[valueStart:])
			out.WriteString(masked)
			start += length
		}
	}
}

func maskAssignment(name, line, separator, rest string) (string, int) {
	// A setting on its own line may contain spaces and punctuation; inside a log
	// message the value ends earlier to keep the surrounding text.
	ownLine := settingPrefix.MatchString(line)
	if strings.Contains(separator, ":") && quotedValue.FindString(rest) == "" {
		// "name: text" inside a message is usually an explanation, not a value.
		if !ownLine && !strings.Contains(line, "{") {
			return "", 0
		}
		text, _, _ := strings.Cut(rest, "\n")
		// A trailing YAML comment says nothing about the value before it.
		if !strings.Contains(text, " #") && failureText.MatchString(text) {
			return "", 0
		}
	}
	if strings.EqualFold(name, "pass") && counterValue.MatchString(rest) {
		return "", 0
	}
	return maskValue(name, rest, ownLine)
}

// maskValue returns the replacement for the value at the start of text and the
// number of bytes it replaces.
func maskValue(name, text string, ownLine bool) (string, int) {
	if quoted := quotedValue.FindString(text); quoted != "" {
		quote := quoted[:1]
		if quote == `\` {
			quote = quoted[:2]
		}
		if value := quoted[len(quote) : len(quoted)-len(quote)]; value == "" || emptyValue.MatchString(value) || isKeyPath(name, value) {
			return quoted, len(quoted)
		}
		return quote + maskedSecret + quote, len(quoted)
	}
	value := inlineValue.FindString(text)
	if ownLine {
		value = text
		if end := strings.IndexAny(text, "\r\n"); end >= 0 {
			value = text[:end]
		}
	}
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || strings.HasPrefix(trimmed, maskedSecret) || emptyValue.MatchString(trimmed) || isKeyPath(name, trimmed) ||
		(name == "passwd" && nameServices.MatchString(trimmed)) { // nsswitch.conf
		return "", 0 // Continue scanning inside, for example in a JSON object.
	}
	return maskedSecret, len(value)
}

// isSecretName checks the last meaningful word, so db_password and apiKey match
// while token_count and password_file do not.
func isSecretName(name string) bool {
	if name == "NOPASSWD" || name == "PASSWD" { // sudoers tags
		return false
	}
	words := nameWords(name)
	for len(words) > 1 && slices.Contains([]string{"base", "hash", "value"}, words[len(words)-1]) {
		words = words[:len(words)-1]
	}
	if len(words) == 0 {
		return false
	}
	last := words[len(words)-1]
	switch last {
	case "pass", "credential", "credentials":
		return true
	case "pwd":
		return name != "PWD" // The shell's working directory.
	case "key":
		return len(words) > 1 && slices.Contains([]string{
			"api", "access", "secret", "private", "encryption", "signing", "auth", "account", "master", "shared",
		}, words[len(words)-2])
	}
	for _, suffix := range []string{"password", "passwd", "passphrase", "secret", "token", "apikey", "secretkey", "accesskey", "privatekey"} {
		if strings.HasSuffix(last, suffix) {
			return true
		}
	}
	return false
}

// nameWords splits snake, kebab, dotted and camel case and drops digits.
func nameWords(name string) []string {
	var words []string
	var word []rune
	flush := func() {
		if len(word) > 0 {
			words = append(words, strings.ToLower(string(word)))
			word = nil
		}
	}
	previousLower := false
	for _, char := range name {
		if !unicode.IsLetter(char) {
			flush()
			previousLower = false
			continue
		}
		if unicode.IsUpper(char) && previousLower {
			flush()
		}
		word = append(word, char)
		previousLower = unicode.IsLower(char)
	}
	flush()
	return words
}

// isKeyPath keeps the location of a key file, which is useful and not secret.
func isKeyPath(name, value string) bool {
	return strings.HasSuffix(strings.ToLower(name), "key") && strings.HasPrefix(value, "/") && !strings.ContainsAny(value, " +=")
}
