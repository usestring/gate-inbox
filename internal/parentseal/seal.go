// Package parentseal marks a message Gate Inbox types into a session so the
// session's own hook can tell, from the store and not from the text, who sent
// it.
//
// Every message another agent sends is typed into the recipient's prompt, where
// the recipient reads it as one more user turn. Words can say who sent it, but
// the sender writes words too, and a sibling can quote a parent's message word
// for word after reading it off the parent's pane. So the seal is not a word
// the recipient is asked to believe. It is an Ed25519 signature over the
// delivered text, made with a key only the board reads, and it is checked by
// Gate Inbox's own UserPromptSubmit hook in the recipient's harness, which
// reports its verdict as hook context the harness keeps apart from typed text.
//
// The check needs only the public half of the key. That is what lets the hook
// run inside a session confined away from the key directory: such a session
// sees the public key read-only and nothing else there. The private key is
// never typed, printed, drawn in a pane or given to a model, so read_session
// and the transcripts have nothing of it to show. What the pane does show, the
// seal line, is bound to one message id, one recipient, one sender and the
// exact text above it, and the hook accepts each message id once, so a copied
// seal verifies nothing new.
package parentseal

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base32"
	"encoding/base64"
	"regexp"
	"strconv"
	"strings"
)

// Version names the seal format Gate Inbox writes; a change to what the
// signature covers, or to how it is spelled, bumps it. v3 spells the same
// Ed25519 signature in unpadded base64url, 86 characters where v2's base32
// took 103, on every message an agent receives. The version is part of what
// is signed, so a token cannot be carried from one format's line to the
// other's.
const Version = "v3"

// legacyVersion is the format a hook still accepts, so messages sealed before
// an upgrade verify after it.
const legacyVersion = "v2"

// linePrefix opens every seal line. Bodies are neutralised against it (see
// Neutralise), so only Gate Inbox's delivery path ever writes it.
const linePrefix = "[gate-inbox seal "

// attestPrefix opens the attestation block Gate Inbox writes beside a relayed
// approval. It is neutralised in bodies for the same reason.
const AttestPrefix = "[gate-inbox relay attestation "

var sealLine = regexp.MustCompile(`^\[gate-inbox seal (?:v2 m=([0-9]+) s=([A-Z2-7]{103})|v3 m=([0-9]+) s=([A-Za-z0-9_-]{86}))\]$`)

var (
	tokenEncoding  = base64.RawURLEncoding
	legacyEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)
)

// sealMatch reads a seal line's message id and token, whichever format it is.
func sealMatch(line string) (string, string, bool) {
	match := sealLine.FindStringSubmatch(line)
	switch {
	case match == nil:
		return "", "", false
	case match[1] != "":
		return match[1], match[2], true
	default:
		return match[3], match[4], true
	}
}

// Sign is the seal token for one delivery: a signature over which message, to
// whom, from whom, and the text typed above the seal, with whitespace runs
// collapsed so a terminal's paste handling cannot break it.
func Sign(key ed25519.PrivateKey, messageID int64, recipient, sender, text string) string {
	return tokenEncoding.EncodeToString(ed25519.Sign(key, signed(Version, messageID, recipient, sender, text)))
}

func signed(version string, messageID int64, recipient, sender, text string) []byte {
	var b bytes.Buffer
	for _, part := range []string{"gate-inbox-seal-" + version, strconv.FormatInt(messageID, 10), recipient, sender,
		normalise(text)} {
		b.WriteString(part)
		b.WriteByte(0)
	}
	return b.Bytes()
}

// Line is the seal line Gate Inbox appends as the final line of a delivery.
func Line(messageID int64, token string) string {
	return linePrefix + Version + " m=" + strconv.FormatInt(messageID, 10) + " s=" + token + "]"
}

// Seal appends the seal line for text to it.
func Seal(key ed25519.PrivateKey, messageID int64, recipient, sender, text string) string {
	return text + "\n" + Line(messageID, Sign(key, messageID, recipient, sender, text))
}

// Split reads a submitted prompt back into the text that was sealed and the
// seal's message id and token. Only the prompt's final non-blank line is
// read: a seal anywhere else is quoted text, not Gate Inbox's.
//
// Claude Code hands a hook a pasted prompt inside one <pasted_content id="…">
// block. A prompt that is that block and nothing else is read from inside it;
// anything typed around the block leaves the closing tag, not a seal, as the
// final line.
func Split(prompt string) (text string, messageID int64, token string, ok bool) {
	trimmed := UnwrapPaste(strings.TrimSpace(prompt))
	cut := strings.LastIndexByte(trimmed, '\n')
	if cut < 0 {
		return "", 0, "", false
	}
	rawID, token, ok := sealMatch(strings.TrimSpace(trimmed[cut+1:]))
	if !ok {
		return "", 0, "", false
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil {
		return "", 0, "", false
	}
	return trimmed[:cut], id, token, true
}

// Part is one sealed delivery inside a prompt: the text its seal covers and
// the seal's message id and token.
type Part struct {
	Text      string
	MessageID int64
	Token     string
}

// SplitAll reads a prompt that carries one or more sealed deliveries back
// into its parts, oldest first. Gate Inbox types several queued messages in
// one turn as consecutive sealed parts, each closed by its own seal line,
// and each part is checked on its own: a seal covers the text between the
// seal line before it, or the start of the prompt, and itself.
//
// The rule Split keeps still holds: the prompt's final non-blank line must
// be a seal, so anything typed after the last part leaves no part at all.
// A seal line earlier in the prompt can only be Gate Inbox's, because
// Neutralise defuses every imitation in a body. A prompt with one seal gives
// exactly what Split gives.
func SplitAll(prompt string) ([]Part, bool) {
	trimmed := UnwrapPaste(strings.TrimSpace(prompt))
	lines := strings.Split(trimmed, "\n")
	var parts []Part
	start := 0
	for i, line := range lines {
		rawID, token, ok := sealMatch(strings.TrimSpace(line))
		if !ok {
			continue
		}
		id, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil || i == start {
			return nil, false
		}
		parts = append(parts, Part{Text: strings.Join(lines[start:i], "\n"), MessageID: id, Token: token})
		start = i + 1
	}
	if len(parts) == 0 || start != len(lines) {
		return nil, false
	}
	return parts, true
}

var pasteOpen = regexp.MustCompile(`^<pasted_content id="([^"<>]{1,64})">\r?\n`)

// UnwrapPaste returns the inside of prompt when prompt is exactly one
// pasted_content block, and prompt itself otherwise.
func UnwrapPaste(prompt string) string {
	open := pasteOpen.FindStringSubmatch(prompt)
	if open == nil {
		return prompt
	}
	closing := `</pasted_content id="` + open[1] + `">`
	if !strings.HasSuffix(prompt, closing) {
		return prompt
	}
	inner := prompt[len(open[0]) : len(prompt)-len(closing)]
	if strings.Contains(inner, closing) {
		return prompt
	}
	return strings.TrimRight(inner, " \t\r\n")
}

// Verify reports whether token is the seal for text, checked with the
// public key.
func Verify(key ed25519.PublicKey, messageID int64, recipient, sender, text, token string) bool {
	if len(key) != ed25519.PublicKeySize {
		return false
	}
	// The two formats' tokens differ in length, so the token says which one
	// signed it, and the version it names is what the signature must cover.
	version, decode := Version, tokenEncoding.DecodeString
	if len(token) != tokenEncoding.EncodedLen(ed25519.SignatureSize) {
		version, decode = legacyVersion, legacyEncoding.DecodeString
	}
	sig, err := decode(token)
	return err == nil && ed25519.Verify(key, signed(version, messageID, recipient, sender, text), sig)
}

// Neutralise defuses anything in a message body that imitates Gate Inbox's
// own marks, so a body can quote a seal, an attestation, an envelope header
// or a <gi-…> message tag without it reading as one. The seal would not
// verify anyway (it is not the final line, and it is bound to another
// message's text), and a body cannot close a tag whose nonce did not exist
// when it was written; this keeps a model reading the pane from being misled
// by the look of it.
func Neutralise(body string) string {
	body = imitation.ReplaceAllStringFunc(body, func(found string) string {
		return "[quoted, not verified: " + found[1:]
	})
	body = headerImitation.ReplaceAllString(body, "$1[quoted, not verified: gate-inbox$2]")
	return tagImitation.ReplaceAllString(body, "<${1}quoted gi-")
}

var (
	imitation       = regexp.MustCompile(`(?i)\[\s*gate-inbox\s+(seal|relay\s+attestation)\b`)
	headerImitation = regexp.MustCompile(`(?im)^(\s*)\[\s*gate-inbox( +\d+/\d+)?\s*\]`)
	tagImitation    = regexp.MustCompile(`(?i)<\s*(/?)\s*gi-`)
)

// Tag matches a message tag as Gate Inbox writes it, <gi-NONCE>, with the
// nonce from rand.Text: eight characters of base32.
var Tag = regexp.MustCompile(`<gi-[A-Z2-7]{8}>`)

func normalise(text string) string { return strings.Join(strings.Fields(text), " ") }
