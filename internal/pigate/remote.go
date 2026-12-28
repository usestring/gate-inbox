package pigate

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"
)

// An ssh session to one of the user's own machines ([pi_auto_mode] own_hosts
// in the board's config) is everyday work: reading a log on the user's own
// server is no more dangerous than reading one here. So the danger list does
// not refuse ssh, scp, sftp or mosh to such a host out of hand. It reads the
// command run there as it reads a local one and leaves the rest to the
// classifier, which is told the host is the user's own. Every other host
// stays on the list, as does a call whose options could run a local command,
// open a tunnel or forward the user's keys, and one whose remote side the
// gate cannot read.

// remote decides an ssh, scp, sftp or mosh call for the danger list.
func (r *commandReader) remote(name string, args []string) (string, bool) {
	t, ok := remoteCall(name, args, r.call.OwnHosts)
	if !ok {
		return "a remote command (" + name + ")", true
	}
	for _, path := range t.local {
		if startupPath(r.at(), path) {
			return "a write to a shell start-up or agent settings file (" + path + ")", true
		}
	}
	if !t.runs {
		return "", false
	}
	if t.command == "" || readsStdinScript(t.command) {
		return "a remote shell the gate cannot read (" + name + " " + t.host + ")", true
	}
	there := r.at()
	there.Cwd = "" // the remote directory is unknown, so nothing there is scratch
	if why, ok := dangerousCommand(there, t.command, r.depth+1); ok {
		return why + ", on " + t.host, true
	}
	return "", false
}

// remoteTarget is a remote call to one of the user's own machines.
type remoteTarget struct {
	host string
	// runs says the call runs command there (ssh, mosh); a copy runs none.
	runs    bool
	command string
	// local are a copy's paths on this machine.
	local []string
}

// remoteCall reads a call to ssh, scp, sftp or mosh with args, and reports
// whether it reaches only hosts in own, with options the gate knows to be
// plain.
func remoteCall(name string, args, own []string) (remoteTarget, bool) {
	if len(own) == 0 || slices.Contains(args, "") {
		return remoteTarget{}, false
	}
	switch name {
	case "ssh":
		return sshCall(args, own)
	case "scp":
		return copyCall(args, own, "346BCOpqRrTv", "ciloP", false)
	case "sftp":
		return copyCall(args, own, "46aCfNpqrv", "BciloPR", true)
	case "mosh":
		return moshCall(args, own)
	}
	return remoteTarget{}, false
}

func sshCall(args, own []string) (remoteTarget, bool) {
	login := ""
	rest, ok := sshOptions(args, "46aCgGkqTtvxn", "cilmop", true, &login)
	if !ok || len(rest) == 0 {
		return remoteTarget{}, false
	}
	dest := rest[0]
	// OpenSSH reads options after the destination too, up to the command.
	rest, ok = sshOptions(rest[1:], "46aCgGkqTtvxn", "cilmop", true, &login)
	if !ok {
		return remoteTarget{}, false
	}
	user, host := splitDestination(dest)
	user, ok = oneLogin(user, login)
	if !ok || !ownHost(user, host, own) {
		return remoteTarget{}, false
	}
	return remoteTarget{host: host, runs: true, command: strings.Join(rest, " ")}, true
}

// copyCall reads scp, or sftp when retrieving: every remote path must be on
// one of own, and an sftp call must name what it fetches, since an
// interactive one takes its commands from where the gate cannot read them.
func copyCall(args, own []string, flags, values string, fetch bool) (remoteTarget, bool) {
	login := ""
	paths, ok := sshOptions(args, flags, values, false, &login)
	if !ok || len(paths) == 0 {
		return remoteTarget{}, false
	}
	var t remoteTarget
	for i, p := range paths {
		user, host, path, isRemote := splitRemotePath(p)
		if !isRemote {
			if fetch && i == 0 {
				return remoteTarget{}, false
			}
			t.local = append(t.local, p)
			continue
		}
		if fetch && (i != 0 || path == "") {
			return remoteTarget{}, false
		}
		user, ok = oneLogin(user, login)
		if !ok || !ownHost(user, host, own) {
			return remoteTarget{}, false
		}
		t.host = host
	}
	return t, t.host != ""
}

func moshCall(args, own []string) (remoteTarget, bool) {
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		a := args[i]
		switch {
		case a == "--":
			i++
		case slices.Contains([]string{"-4", "-6", "-a", "-n", "--no-init"}, a),
			strings.HasPrefix(a, "--predict="), strings.HasPrefix(a, "--family="), strings.HasPrefix(a, "--port="):
			continue
		case a == "-p" && i+1 < len(args):
			i++
			continue
		default:
			return remoteTarget{}, false
		}
		break
	}
	if i >= len(args) {
		return remoteTarget{}, false
	}
	user, host := splitDestination(args[i])
	rest := args[i+1:]
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	if !ownHost(user, host, own) {
		return remoteTarget{}, false
	}
	return remoteTarget{host: host, runs: true, command: strings.Join(rest, " ")}, true
}

// plainSSHOptions are the -o settings that change how ssh connects or logs,
// never where it connects, what it runs here or what it forwards.
var plainSSHOptions = map[string]bool{
	"addressfamily": true, "batchmode": true, "checkhostip": true, "compression": true, "connectionattempts": true,
	"connecttimeout": true, "hashknownhosts": true, "identitiesonly": true, "identityfile": true, "ipqos": true,
	"kbdinteractiveauthentication": true, "loglevel": true, "numberofpasswordprompts": true,
	"passwordauthentication": true, "port": true, "preferredauthentications": true, "pubkeyauthentication": true,
	"requesttty": true, "serveralivecountmax": true, "serveraliveinterval": true, "stricthostkeychecking": true,
	"tcpkeepalive": true, "updatehostkeys": true, "user": true, "visualhostkey": true,
}

// sshOptions reads leading options in ssh's grammar: flags may be bundled
// and an option's value is the rest of its word or the next word. flags are
// the plain flags allowed, values the plain options taking a value; any
// other option fails the read. A login named with -o User, or with -l where
// lLogin says -l names one (scp and sftp take it for a bandwidth limit), is
// put in login. It returns the words after the options.
func sshOptions(args []string, flags, values string, lLogin bool, login *string) ([]string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return args[i+1:], true
		}
		if len(a) < 2 || a[0] != '-' {
			return args[i:], true
		}
		for j := 1; j < len(a); j++ {
			c := a[j]
			if strings.IndexByte(flags, c) >= 0 {
				continue
			}
			if strings.IndexByte(values, c) < 0 {
				return nil, false
			}
			value := a[j+1:]
			if value == "" {
				if i+1 >= len(args) {
					return nil, false
				}
				i++
				value = args[i]
			}
			switch c {
			case 'l':
				if lLogin {
					*login = value
				}
			case 'o':
				key, val := splitSSHOption(value)
				switch {
				case key == "user":
					*login = val
				case (key == "userknownhostsfile" || key == "globalknownhostsfile") && val == "/dev/null":
				case !plainSSHOptions[key]:
					return nil, false
				}
			}
			break
		}
	}
	return nil, true
}

// oneLogin is the login a call uses, given the one in its destination and
// the one its options name. Which of two different ones ssh takes depends on
// their order, so a call naming two is not read at all.
func oneLogin(dest, option string) (string, bool) {
	if dest != "" && option != "" && dest != option {
		return "", false
	}
	if dest == "" {
		return option, true
	}
	return dest, true
}

func splitSSHOption(option string) (key, value string) {
	option = strings.TrimSpace(option)
	i := strings.IndexAny(option, "= \t")
	if i < 0 {
		return strings.ToLower(option), ""
	}
	return strings.ToLower(option[:i]), strings.TrimSpace(strings.TrimLeft(option[i:], "= \t"))
}

// splitDestination reads ssh's [user@]host or ssh://[user@]host[:port].
func splitDestination(dest string) (user, host string) {
	if rest, ok := strings.CutPrefix(dest, "ssh://"); ok {
		if strings.Contains(rest, "/") {
			return "", ""
		}
		user, host = cutUser(rest)
		return user, stripPort(host)
	}
	return cutUser(dest)
}

// splitRemotePath reads a copy's operand: [user@]host:path, scp://[user@]host[:port]/path,
// or a local path, which has no colon before its first slash.
func splitRemotePath(p string) (user, host, path string, remote bool) {
	for _, scheme := range []string{"scp://", "sftp://"} {
		if rest, ok := strings.CutPrefix(p, scheme); ok {
			authority, path, _ := strings.Cut(rest, "/")
			user, host = cutUser(authority)
			return user, stripPort(host), path, true
		}
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, ".") || strings.HasPrefix(p, "~") {
		return "", "", "", false
	}
	authority, path := "", ""
	if strings.Contains(p, "[") {
		close := strings.Index(p, "]:")
		if close < 0 {
			return "", "", "", false
		}
		authority, path = p[:close+1], p[close+2:]
	} else {
		var found bool
		authority, path, found = strings.Cut(p, ":")
		if !found || strings.Contains(authority, "/") {
			return "", "", "", false
		}
	}
	user, host = cutUser(authority)
	return user, strings.Trim(host, "[]"), path, true
}

func cutUser(authority string) (user, host string) {
	if i := strings.LastIndexByte(authority, '@'); i >= 0 {
		return authority[:i], authority[i+1:]
	}
	return "", authority
}

func stripPort(host string) string {
	if strings.HasPrefix(host, "[") {
		if end := strings.IndexByte(host, ']'); end > 0 {
			return host[1:end]
		}
		return ""
	}
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		return host[:i]
	}
	return host
}

// ownHost reports whether user@host is one of own: an entry naming a host
// covers any login there, and one naming user@host only that login.
func ownHost(user, host string, own []string) bool {
	host = strings.ToLower(host)
	if host == "" || strings.ContainsAny(host, "/ \t$`") {
		return false
	}
	for _, entry := range own {
		entry = strings.ToLower(strings.TrimSpace(entry))
		wantUser, wantHost := cutUser(entry)
		if wantHost == host && (wantUser == "" || wantUser == strings.ToLower(user)) {
			return true
		}
	}
	return false
}

// readsStdinScript reports a remote command that runs a script it reads
// from its input, which the gate never sees whole.
func readsStdinScript(command string) bool {
	words := strings.Fields(command)
	if len(words) == 0 {
		return true
	}
	switch filepath.Base(words[0]) {
	case "bash", "sh", "zsh", "dash", "ksh", "fish":
		return !slices.Contains(words[1:], "-c")
	case "python", "python3", "perl", "ruby", "node", "php":
		return len(words) == 1 || slices.Contains(words[1:], "-") || slices.Contains(words[1:], "-s")
	}
	return false
}

// ownHostsReached are the user's own machines a shell command reaches with
// ssh, scp, sftp or mosh, for the classifier to be told. A command run
// through bash -c or eval is not looked into.
func ownHostsReached(command string, own []string) []string {
	if len(own) == 0 || command == "" {
		return nil
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return nil
	}
	var hosts []string
	var r commandReader
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		words := r.words(call)
		for len(words) > 0 && (wrappers[words[0]] || words[0] == "timeout") {
			timeout := words[0] == "timeout"
			words = words[1:]
			for len(words) > 0 && (strings.HasPrefix(words[0], "-") || strings.Contains(words[0], "=")) {
				words = words[1:]
			}
			if timeout && len(words) > 0 {
				words = words[1:]
			}
		}
		if len(words) == 0 {
			return true
		}
		if t, ok := remoteCall(filepath.Base(words[0]), words[1:], own); ok && !slices.Contains(hosts, t.host) {
			hosts = append(hosts, t.host)
		}
		return true
	})
	return hosts
}

// namedKey is a tmux key name that sends a key rather than text.
var namedKey = regexp.MustCompile(`^(?:Enter|Escape|Tab|BTab|BSpace|Space|Up|Down|Left|Right|Home|End|PageUp|PageDown|PPage|NPage|DC|IC|F(?:[1-9]|1[0-2]))$`)

// isTmuxKey reports whether a send_terminal key is one tmux sends as a key
// rather than typing as text: a named key, with any modifiers, or a single
// character held with Ctrl or Meta. tmux types a name it does not know as
// literal text, and Shift on a character types the character itself, so
// anything else counts as typed text.
func isTmuxKey(key string) bool {
	ctrlOrMeta := false
	for len(key) > 2 && key[1] == '-' && strings.ContainsRune("CMS", rune(key[0])) {
		ctrlOrMeta = ctrlOrMeta || key[0] != 'S'
		key = key[2:]
	}
	if namedKey.MatchString(key) {
		return true
	}
	return ctrlOrMeta && utf8.RuneCountInString(key) == 1
}

// typedText is what a send_terminal call types at the terminal's prompt.
func typedText(input map[string]any) string {
	if command, _ := input["command"].(string); command != "" {
		return command
	}
	keys, _ := input["keys"].([]any)
	var text []string
	for _, k := range keys {
		if s, _ := k.(string); s != "" && !isTmuxKey(s) {
			text = append(text, s)
		}
	}
	return strings.Join(text, " ")
}
