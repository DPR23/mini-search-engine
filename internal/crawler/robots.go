package crawler

import (
	"bufio"
	"strconv"
	"strings"
	"time"
)

// robotsRules is the parsed robots.txt policy that applies to our user agent.
// Website owners use robots.txt to tell crawlers which paths to avoid; a
// well-behaved crawler must respect it (RFC 9309).
type robotsRules struct {
	rules       []robotsRule
	crawlDelay  time.Duration
	disallowAll bool
}

type robotsRule struct {
	allow   bool
	pattern string
}

var allowAll = robotsRules{}

// parseRobots extracts the rules for agent from a robots.txt body. Groups that
// name our agent take precedence; otherwise the "*" group applies.
func parseRobots(body, agent string) robotsRules {
	agent = strings.ToLower(agent)
	type group struct {
		agents []string
		rules  []robotsRule
		delay  time.Duration
	}
	var groups []*group
	var cur *group
	lastWasAgent := false

	sc := bufio.NewScanner(strings.NewReader(body))
	for sc.Scan() {
		line := sc.Text()
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)
		switch key {
		case "user-agent":
			if cur == nil || !lastWasAgent {
				cur = &group{}
				groups = append(groups, cur)
			}
			cur.agents = append(cur.agents, strings.ToLower(val))
			lastWasAgent = true
			continue
		case "allow", "disallow":
			if cur != nil && val != "" {
				cur.rules = append(cur.rules, robotsRule{allow: key == "allow", pattern: val})
			}
		case "crawl-delay":
			if cur != nil {
				if secs, err := strconv.ParseFloat(val, 64); err == nil && secs > 0 {
					cur.delay = time.Duration(secs * float64(time.Second))
				}
			}
		}
		lastWasAgent = false
	}

	var specific, wildcard robotsRules
	foundSpecific := false
	for _, g := range groups {
		isSpecific, isWildcard := false, false
		for _, a := range g.agents {
			if a == "*" {
				isWildcard = true
			} else if a != "" && strings.Contains(agent, a) {
				isSpecific = true
			}
		}
		target := &wildcard
		if isSpecific {
			target, foundSpecific = &specific, true
		} else if !isWildcard {
			continue
		}
		target.rules = append(target.rules, g.rules...)
		target.crawlDelay = max(target.crawlDelay, g.delay)
	}
	if foundSpecific {
		return specific
	}
	return wildcard
}

// Allowed reports whether path (including any ?query) may be crawled. The
// longest matching rule wins; on a tie, Allow beats Disallow.
func (r robotsRules) Allowed(path string) bool {
	if r.disallowAll {
		return false
	}
	bestLen, allowed := -1, true
	for _, rule := range r.rules {
		if !matchPattern(rule.pattern, path) {
			continue
		}
		n := len(rule.pattern)
		if n > bestLen || (n == bestLen && rule.allow) {
			bestLen, allowed = n, rule.allow
		}
	}
	return allowed
}

// matchPattern implements robots.txt path matching: a rule matches a prefix of
// the path, '*' matches any run of characters, and a trailing '$' anchors the
// rule to the end of the path.
func matchPattern(pattern, path string) bool {
	anchored := strings.HasSuffix(pattern, "$")
	if anchored {
		pattern = pattern[:len(pattern)-1]
	}
	parts := strings.Split(pattern, "*")
	if !strings.HasPrefix(path, parts[0]) {
		return false
	}
	pos := len(parts[0])
	if len(parts) == 1 {
		return !anchored || pos == len(path)
	}
	// Greedy leftmost matching of the middle parts is correct for globs that
	// only contain '*'.
	for _, part := range parts[1 : len(parts)-1] {
		k := strings.Index(path[pos:], part)
		if k < 0 {
			return false
		}
		pos += k + len(part)
	}
	last := parts[len(parts)-1]
	if anchored {
		return len(path)-pos >= len(last) && strings.HasSuffix(path, last)
	}
	return strings.Contains(path[pos:], last)
}
