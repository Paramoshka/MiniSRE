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

	authorizationValue = regexp.MustCompile(`(?i)(authorization\\?["']?[ \t]*[:=][ \t]*\\?["']?(?:(?:basic|bearer|digest|token|negotiate|apikey)[ \t]+)?)[^\s"'\\][^\r\n"'\\]*`)
	bearerValue        = regexp.MustCompile(`(?i)\b(bearer[ \t]+)[A-Za-z0-9._~+/=-]{16,}`)
	urlPassword        = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s/:@"']*:)[^\s/"']+@`)
	secretFlag         = regexp.MustCompile(`(?i)((?:^|\s)--?[a-z0-9-]*(?:password|passwd|passphrase|token|secret|api-key)[ \t]+)[^\s-]\S*`)
	knownToken         = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*` + // JWT
		`|\b(?:AKIA|ASIA)[A-Z0-9]{16}\b` +
		`|\bgh[opsur]_[A-Za-z0-9]{36,}|\bgithub_pat_[A-Za-z0-9_]{22,}|\bglpat-[A-Za-z0-9_-]{20,}` +
		`|\bxox[abeprs]-[A-Za-z0-9-]{10,}|\bsk-[A-Za-z0-9_-]{20,}`)

	// Candidates only: isSecretName decides by whole words.
	secretAssignment = regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:pass|pwd|secret|token|key|credential)[a-z0-9_.-]*)\\?["']?[ \t]*[:=][ \t]*`)
	quotedValue      = regexp.MustCompile(`^(?:\\"(?:[^"\\\r\n]|\\[^"\r\n])*\\"|"(?:[^"\\\r\n]|\\.)*"|'[^'\r\n]*')`)
	inlineValue      = regexp.MustCompile(`^(?:[^\s"'&\\]|\\[^nrt"'\s])+`)
	nameServices     = regexp.MustCompile(`^(?:files|compat|db|sss|systemd|ldap|winbind)(?:\s|$)`)
	settingPrefix    = regexp.MustCompile(`^[ \t]*(?:\d+(?:[:-]|[ \t]))?[ \t]*(?:-[ \t]+)?(?:export[ \t]+)?["']?$`)
	emptyValue       = regexp.MustCompile(`(?i)^(?:null|nil|<nil>|none|true|false|~|[|>][+-]?|[{\[]|[{\[]["{\[].*|\$\{\w+\}|\{\{.*\}\})[,;]?$`)
)

// maskSecrets hides values that look like credentials. It recognizes common
// formats only and cannot guarantee that no secret remains.
func maskSecrets(text string) string {
	text = privateKeyBlock.ReplaceAllString(text, "[redacted private key]")
	text = base64Block.ReplaceAllString(text, "[redacted base64 block]\n")
	text = urlPassword.ReplaceAllString(text, "${1}"+maskedSecret+"@")
	text = authorizationValue.ReplaceAllString(text, "${1}"+maskedSecret)
	text = bearerValue.ReplaceAllString(text, "${1}"+maskedSecret)
	text = knownToken.ReplaceAllString(text, maskedSecret)
	text = maskAssignments(text)
	return secretFlag.ReplaceAllString(text, "${1}"+maskedSecret)
}

func maskAssignments(text string) string {
	var out strings.Builder
	for start := 0; ; {
		match := secretAssignment.FindStringSubmatchIndex(text[start:])
		if match == nil {
			out.WriteString(text[start:])
			return out.String()
		}
		nameStart, nameEnd, valueStart := start+match[2], start+match[3], start+match[1]
		out.WriteString(text[start:valueStart])
		start = valueStart
		if name := text[nameStart:nameEnd]; isSecretName(name) {
			// A setting on its own line may contain spaces and punctuation; inside a
			// log message the value ends earlier to keep the surrounding text.
			line := text[strings.LastIndexByte(text[:nameStart], '\n')+1 : nameStart]
			masked, length := maskValue(name, text[valueStart:], settingPrefix.MatchString(line))
			out.WriteString(masked)
			start += length
		}
	}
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
