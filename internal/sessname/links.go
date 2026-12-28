package sessname

import "regexp"

// linkPattern is an http(s) URL, with the angle brackets and |label Slack
// wraps a pasted link in.
var linkPattern = regexp.MustCompile(`(?i)<?\bhttps?://[^\s>]+>?`)

// linkFiller are the words that come with a pasted link and say nothing of
// what it is about: the kind of thing it points at, and asking somebody to
// look at it. Next to a link they are as empty as a stopword.
var linkFiller = map[string]bool{
	"channel": true, "channels": true, "comment": true, "comments": true,
	"conversation": true, "dm": true, "link": true, "links": true,
	"message": true, "messages": true, "msg": true, "page": true, "post": true,
	"posts": true, "slack": true, "thread": true, "threads": true, "url": true,
	"can": true, "could": true, "would": true, "will": true, "please": true,
	"pls": true, "plz": true, "look": true, "take": true, "see": true,
	"read": true, "here": true, "there": true, "out": true, "one": true,
	"hey": true, "hi": true, "fyi": true, "re": true, "thoughts": true,
	"thanks": true, "thx": true, "below": true, "above": true,
}

// OnlyLinks reports whether prompt is one or more http(s) links and nothing
// that says what they are about: once the links are gone, every word left is
// a stopword, a verb, a generic noun or link filler. "<link> check this
// thread out" is only links; "<link> what alerts do I need to own" is not.
// Such a prompt gives the agent's conversation title nothing to name but the
// site, so the session's name has to come from what the link says.
func OnlyLinks(prompt string) bool {
	if !linkPattern.MatchString(prompt) {
		return false
	}
	for _, word := range split(tokenize(linkPattern.ReplaceAllString(prompt, " "))) {
		if !stopwords[word] && !leadingVerbs[word] && !genericNouns[word] && !joiners[word] && !linkFiller[word] {
			return false
		}
	}
	return true
}
