package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type tcase struct {
	sec, title string
	should     bool // a SHOULD: failing it is a warning
	run        func(r *runner)
}

// Section titles of level2.md.
var sections = map[string]string{
	"4.4": "QoS", "4.5": "Retained messages", "4.6": "Last Will and Testament", "5": "Topic structure",
	"7": "Common fields", "8": "Message: apparatus/connection", "10": "Message: lights", "11": "Message: clock",
	"12.1": "Message: blade_contact", "12.2": "Message: contacts", "13": "Message: score", "14": "Message: state",
	"15": "Message: fencers", "16": "Message: match", "19": "Message: uw2f", "20": "Message: medical",
	"24": "Message: control", "25.3": "State transition table", "25.5": "Score publishing behaviour",
	"25.6": "Clock publishing behaviour", "25.8": "ACK and NAK handling",
	"27.2": "The seq field", "27.4": "Detecting a new session", "28.3": "Flag values",
	"29.1": "Protocol identifier and version", "29.4": "Adding enumerated values", "26.3": "Versioning and field obligations",
}

var names = map[string]string{"W": "Waiting", "H": "Halt", "F": "Fencing", "P": "Pause", "E": "Ending"}

// The messages of the specification's own examples (Sections 15 and 16).
var fencers = O{
	"left", O{"fencer", O{"id", "32", "name", "B. Panini", "nation", "ITA", "club", "Club Scherma Roma", "club_abbr", "CSR"},
		"coach", O{"id", "c1", "name", "M. Rossi", "nation", "ITA"}},
	"right", O{"fencer", O{"id", "28", "name", "P. Martin", "nation", "FRA", "club", "Cercle d'Escrime de Paris", "club_abbr", "CEP"},
		"coach", O{"id", "c2", "name", "J. Dupont", "nation", "FRA"}},
	"common", O{"referee", O{"id", "132", "name", "J. Smith", "nation", "GBR"}},
}

func match(typ, phase string, round, periods int) O {
	m := O{"weapon", "E", "type", typ, "competition", "efj-eq", "phase_type", phase, "phase", "3", "poule", "A32", "match", 12, "round", round}
	if periods > 0 {
		m = append(m, "periods", periods)
	}
	return m
}

func score(left, right int, yellowLeft bool, redRight int, priority string) O {
	return O{
		"right", O{"score", right, "status", "U", "yellow_card", false, "red_cards", redRight, "black_card", false},
		"left", O{"score", left, "status", "U", "yellow_card", yellowLeft, "red_cards", 0, "black_card", false},
		"priority", priority}
}

func all(ps ...func(msg) bool) func(msg) bool {
	return func(m msg) bool {
		for _, p := range ps {
			if !p(m) {
				return false
			}
		}
		return true
	}
}

func not(p func(msg) bool) func(msg) bool { return func(m msg) bool { return !p(m) } }

// becomes waits until the newest apparatus message of a type satisfies p.
func (r *runner) becomes(typ, what string, p func(msg) bool) msg {
	for end := time.Now().Add(r.timeout); ; time.Sleep(5 * time.Millisecond) {
		m := r.last(typ)
		if m != nil && p(*m) {
			return *m
		}
		if time.Now().After(end) {
			got := "nothing"
			if m != nil {
				got = m.raw
			}
			fail("apparatus/%s did not become %s within %v, it is %s", typ, what, r.timeout, got)
		}
	}
}

// load gives the apparatus the example bout in Waiting.
func (r *runner) load(m O) {
	r.to("W")
	i := r.mark()
	r.send("software", "fencers", fencers)
	r.send("software", "match", m)
	r.find(i, r.timeout, app("match"))
}

// pause runs a two-second period of a three-period bout out, so a break follows.
func (r *runner) pause() {
	if r.state() == "P" {
		return
	}
	r.load(match("I", "DE", 1, 3))
	r.to("H")
	r.send("software", "clock", O{"running", false, "time_ms", 2000, "time", "0:02.00"})
	r.becomes("clock", "0:02", is("time_ms", 2000))
	i := r.mark()
	r.ask("start")
	if r.find(i, 8*time.Second, all(app("state"), is("state", "P"))) == nil {
		fail("blocked: no state P within 8 s of starting a stopwatch seeded with 0:02 in period 1 of 3")
	}
}

// end ends the bout from Halt with a result that Section 25.4 calls correct,
// so an apparatus that holds back the END of a tied bout is not caught out.
func (r *runner) end(press func()) {
	r.send("software", "score", score(5, 3, false, 0, "N"))
	r.becomes("score", "5:3", all(is("left.score", 5), is("right.score", 3)))
	press()
}

func (r *runner) enter(state string) {
	if state == "P" {
		r.pause()
	} else {
		r.to(state)
	}
}

// reacted accepts what an apparatus that ignores an event must not publish:
// a command, or a state other than the one it is in.
func reacted(state string) func(msg) bool {
	return func(m msg) bool { return app("control")(m) || app("state")(m) && !is("state", state)(m) }
}

func ignored(sec, state, what string, do func(r *runner)) tcase {
	return tcase{sec, names[state] + ": " + what + " ignored", false, func(r *runner) {
		r.enter(state)
		i := r.mark()
		do(r)
		r.never(i, "the apparatus reacted", reacted(state))
	}}
}

func remote(command string, run func(r *runner)) tcase {
	return tcase{"24", "remote/control " + command + " does what the " + command + " button does", false, func(r *runner) {
		defer func() {
			if p, failed := recover().(failure); failed {
				r.manual[command] = true
				panic(p)
			}
		}()
		run(r)
	}}
}

func ackNak(r *runner) {
	r.control("software", "ACK")
	r.control("software", "NAK", "reason", "other")
}

// online has the software go offline and come online again.
func (r *runner) online() int {
	r.send("software", "connection", O{"online", false})
	time.Sleep(200 * time.Millisecond)
	i := r.mark()
	r.send("software", "connection", O{"online", true, "software", "opp2-conformance", "sw_version", "1"})
	return i
}

// The retained state topics of Section 6 that every apparatus has.
var stateTopics = []string{"state", "lights", "clock", "score", "uw2f", "match"}

func (r *runner) republished(i int) {
	var missing []string
	for _, t := range stateTopics {
		if r.find(i, r.timeout, app(t)) == nil {
			missing = append(missing, "apparatus/"+t)
		}
	}
	if missing != nil {
		fail("did not publish %s", strings.Join(missing, ", "))
	}
}

// firstQoS1 checks Section 27.4 on what the apparatus published from position i.
func (r *runner) firstQoS1(i int) {
	will := all(app("connection"), is("online", false)) // the broker's, not the apparatus's
	for _, m := range r.since(i) {
		if m.pub == "apparatus" && m.qos > 0 && !m.retained && !will(m) {
			if m.typ != "connection" || at(m.f, "online") != true {
				fail("the first QoS 1 message was %s %s", m.topic, m.raw)
			}
			return
		}
	}
	fail("no QoS 1 message from the apparatus")
}

func (r *runner) powerOn(i int) {
	r.ask("on")
	if r.find(i, r.slow, all(app("connection"), is("online", true))) == nil {
		r.dead = true
		fail("no apparatus/connection with online true within %v", r.slow)
	}
}

var rebootAt, loadedAt int

var cases = []tcase{
	// ---- switching on and off
	{"8", "the apparatus publishes apparatus/connection with online true", false, func(r *runner) { r.powerOn(0) }},
	{"4.6", "power cut: the broker publishes the will, online false, at QoS 1 and retained", false, func(r *runner) {
		i := r.mark()
		r.ask("off")
		m := r.find(i, r.slow, all(app("connection"), is("online", false)))
		if m == nil {
			fail("no apparatus/connection with online false within %v", r.slow)
		}
		if m.qos != 1 {
			fail("the will has QoS %d", m.qos)
		}
		if kept, ok := r.retained()["apparatus/connection"]; !ok || at(kept.f, "online") != false {
			fail("the will is not retained, the broker holds %q", kept.raw)
		}
	}},
	{"4.6", `the will's payload is {"online": false} and nothing more`, false, func(r *runner) {
		m := r.last("connection")
		if m == nil || at(m.f, "online") != false {
			fail("blocked: no will seen")
		}
		if len(m.f) != 1 {
			fail("the will is %s", m.raw)
		}
	}},
	{"27.4", "after power-on the first QoS 1 message is apparatus/connection with online true", false, func(r *runner) {
		// Start from an empty piste: delete what earlier sessions left retained.
		for _, m := range r.retained() {
			if m.pub == "apparatus" && m.typ != "connection" {
				r.c.Publish(m.topic, 1, true, "").Wait()
			}
		}
		time.Sleep(r.quiet)
		i := r.mark()
		r.powerOn(i)
		r.firstQoS1(i)
	}},
	{"4.5", "after a reboot the apparatus publishes state W", false, func(r *runner) {
		m := r.find(r.boots[len(r.boots)-1], r.slow, app("state"))
		if m == nil || at(m.f, "state") != "W" {
			fail("the first apparatus/state after power-on: %v", m)
		}
	}},

	// ---- the remote's commands. Where one does nothing, the cases after it
	// ask the operator for the apparatus's own button instead.
	remote("BEGIN", func(r *runner) {
		r.to("W")
		i := r.mark()
		r.control("remote", "BEGIN")
		r.expect(i, "apparatus/state H", all(app("state"), is("state", "H")))
	}),
	remote("RESET", func(r *runner) {
		r.to("H")
		r.send("software", "score", score(5, 4, false, 0, "N"))
		r.becomes("score", "5:4", is("left.score", 5))
		r.control("remote", "RESET")
		r.becomes("score", "0:0", all(is("left.score", 0), is("right.score", 0)))
	}),
	remote("END", func(r *runner) {
		r.to("H")
		i := r.mark()
		r.end(func() { i = r.mark(); r.control("remote", "END") })
		r.expect(i, "apparatus/control END", all(app("control"), is("command", "END")))
		r.expect(i, "apparatus/state E", all(app("state"), is("state", "E")))
	}),

	// ---- Waiting
	{"25.3", "Waiting, software comes online, no match loaded: publishes NEXT", false, func(r *runner) {
		r.to("W")
		r.expect(r.online(), "apparatus/control NEXT", all(app("control"), is("command", "NEXT")))
	}},
	{"25.3", "Waiting, software comes online: publishes its current state topics", false, func(r *runner) {
		r.to("W")
		r.republished(r.online())
	}},
	{"25.3", "Waiting, NEXT pressed: publishes NEXT", false, func(r *runner) {
		r.to("W")
		i := r.mark()
		r.ask("next")
		r.expect(i, "apparatus/control NEXT", all(app("control"), is("command", "NEXT")))
	}},
	{"25.3", "Waiting, PREV pressed: publishes PREV", false, func(r *runner) {
		r.to("W")
		i := r.mark()
		r.ask("prev")
		r.expect(i, "apparatus/control PREV", all(app("control"), is("command", "PREV")))
	}},
	ignored("25.8", "W", "ACK and NAK are", ackNak),
	ignored("25.3", "W", "END is", func(r *runner) { r.press("END") }),
	ignored("25.3", "W", "remote HALT is", func(r *runner) { r.control("remote", "HALT") }),
	{"25.3", "Waiting, software/fencers and software/match: the match is loaded and the state stays W", false, func(r *runner) {
		r.to("W")
		loadedAt = r.mark()
		r.send("software", "fencers", fencers)
		r.send("software", "match", match("I", "DE", 1, 3))
		r.expect(loadedAt, "apparatus/match for match 12", all(app("match"), is("match", 12)))
		r.never(loadedAt, "the state changed", reacted("W"))
	}},
	{"25.5", "apparatus/score is published when the apparatus first loads a match", false, func(r *runner) {
		r.expect(loadedAt, "apparatus/score", app("score"))
	}},
	{"16", "apparatus/match echoes the accepted software/match and always has periods", false, func(r *runner) {
		r.to("W")
		i := r.mark()
		r.send("software", "match", match("I", "pool", 1, 1))
		m := r.expect(i, "apparatus/match", app("match"))
		sent := match("I", "pool", 1, 1)
		for k := 0; k < len(sent); k += 2 {
			if got := at(m.f, sent[k].(string)); fmt.Sprint(got) != fmt.Sprint(sent[k+1]) {
				fail("%s is %v, software sent %v: %s", sent[k], got, sent[k+1], m.raw)
			}
		}
	}},
	{"16", "periods absent: 1 for a pool bout, 3 for direct elimination, 9 for a team match", false, func(r *runner) {
		r.to("W")
		for _, c := range []struct {
			typ, phase string
			periods    int
		}{{"I", "pool", 1}, {"I", "DE", 3}, {"T", "DE", 9}} {
			r.send("software", "match", match(c.typ, c.phase, 1, 0))
			r.becomes("match", fmt.Sprintf("type %s, %s, periods %d", c.typ, c.phase, c.periods),
				all(is("type", c.typ), is("phase_type", c.phase), is("periods", c.periods)))
		}
	}},
	{"16", "type, phase_type, round and periods from software are not overridden", false, func(r *runner) {
		r.to("W")
		r.send("software", "match", match("I", "pool", 2, 2))
		r.becomes("match", "type I, pool, round 2 of 2", all(is("type", "I"), is("phase_type", "pool"), is("round", 2), is("periods", 2)))
	}},
	{"15", "software/fencers without its optional fields is taken", false, func(r *runner) {
		r.to("W")
		r.send("software", "fencers", O{
			"left", O{"fencer", O{"id", "7", "name", "A. One", "nation", "GBR"}},
			"right", O{"fencer", O{"id", "8", "name", "B. Two", "nation", "GBR"}}})
		i := r.mark()
		r.send("software", "match", match("I", "pool", 1, 1))
		r.expect(i, "apparatus/match after it", app("match"))
		if m := r.find(i, 0, app("fencers")); m != nil && at(m.f, "left.fencer.id") != "7" {
			fail("apparatus/fencers is %s", m.raw)
		}
	}},
	{"25.3", "Waiting, RESET: back to the first period, format and match kept, state stays W", false, func(r *runner) {
		r.load(match("I", "DE", 2, 3))
		r.becomes("match", "round 2 of 3", all(is("round", 2), is("periods", 3)))
		i := r.mark()
		r.press("RESET")
		r.becomes("match", "round 1 of 3, match 12", all(is("round", 1), is("periods", 3), is("match", 12), is("weapon", "E")))
		r.never(i, "the state changed", reacted("W"))
	}},
	{"25.3", "Waiting, BEGIN: state H and the stopwatch is not started", false, func(r *runner) {
		r.load(match("I", "DE", 1, 3))
		i := r.mark()
		r.press("BEGIN")
		r.expect(i, "apparatus/state H", all(app("state"), is("state", "H")))
		r.never(i, "the stopwatch started", func(m msg) bool {
			return app("state")(m) && !is("state", "H")(m) || app("clock")(m) && is("running", true)(m)
		})
	}},

	// ---- Halt
	ignored("25.3", "H", "BEGIN is", func(r *runner) { r.press("BEGIN") }),
	ignored("25.8", "H", "ACK and NAK are", ackNak),
	ignored("25.3", "H", "NEXT and PREV are", func(r *runner) { r.ask("next"); r.ask("prev") }),
	{"13", "software/score is applied and published as apparatus/score", false, func(r *runner) {
		r.to("H")
		r.send("software", "score", score(3, 2, true, 1, "L"))
		r.becomes("score", "3:2, yellow left, one red right, priority L", all(is("left.score", 3), is("right.score", 2),
			is("left.yellow_card", true), is("right.red_cards", 1), is("priority", "L")))
	}},
	{"26.3", "a version 1.1 message with a field it does not know (an x_ field, Section 29.5) is applied", false, func(r *runner) {
		r.to("H")
		r.send("software", "score", append(score(4, 2, false, 0, "N"), "x_conformance_probe", 1, "version", "1.1"))
		r.becomes("score", "4:2", all(is("left.score", 4), is("right.score", 2)))
	}},
	{"11", "software/clock seeds the stopwatch and leaves it stopped", false, func(r *runner) {
		r.to("H")
		i := r.mark()
		r.send("software", "clock", O{"running", false, "time_ms", 45000, "time", "0:45"})
		r.becomes("clock", "0:45, stopped", all(is("time_ms", 45000), is("running", false)))
		r.never(i, "the state changed", reacted("H"))
	}},
	{"11", "software/clock with running true seeds the value and does not start the stopwatch", false, func(r *runner) {
		r.to("H")
		i := r.mark()
		r.send("software", "clock", O{"running", true, "time_ms", 30000, "time", "0:30"})
		r.becomes("clock", "0:30, stopped", all(is("time_ms", 30000), is("running", false)))
		r.never(i, "the stopwatch started", func(m msg) bool {
			return reacted("H")(m) || app("clock")(m) && is("running", true)(m)
		})
	}},
	{"19", "software/uw2f seeds the passivity timer and the P-cards", false, func(r *runner) {
		r.to("H")
		r.send("software", "uw2f", O{"time_ms", 20000, "time", "0:20", "right", O{"p_card", 1}, "left", O{"p_card", 2}})
		r.becomes("uw2f", "0:20 with P-cards 2 and 1", func(m msg) bool {
			return (is("time_ms", 20000)(m) || is("time", "0:20")(m)) && is("right.p_card", 1)(m) && is("left.p_card", 2)(m)
		})
	}},
	{"25.3", "Halt, software/fencers and software/match: no change of state and no reset of the score", false, func(r *runner) {
		r.to("H")
		r.send("software", "score", score(6, 5, false, 0, "N"))
		r.becomes("score", "6:5", all(is("left.score", 6), is("right.score", 5)))
		i := r.mark()
		r.send("software", "fencers", fencers)
		r.send("software", "match", match("I", "DE", 1, 3))
		r.never(i, "the apparatus left Halt or reset the score", func(m msg) bool {
			return reacted("H")(m) || app("score")(m) && !all(is("left.score", 6), is("right.score", 5))(m)
		})
	}},
	{"25.3", "Active, software comes online: publishes all its current state topics", false, func(r *runner) {
		r.to("H")
		r.republished(r.online())
	}},
	{"25.5", "a point given on the apparatus is published as apparatus/score", false, func(r *runner) {
		r.to("H")
		r.send("software", "score", score(1, 1, false, 0, "N"))
		r.becomes("score", "1:1", all(is("left.score", 1), is("right.score", 1)))
		r.ask("point-left")
		r.becomes("score", "2:1", all(is("left.score", 2), is("right.score", 1)))
	}},
	{"10", "a hit is published as apparatus/lights", false, func(r *runner) {
		r.to("H")
		i := r.mark()
		r.ask("hit-left")
		r.expect(i, "apparatus/lights with left.red true", all(app("lights"), is("left.red", true), is("right.green", false)))
	}},
	{"15", "a swap of sides is published as apparatus/fencers with left and right exchanged verbatim", false, func(r *runner) {
		r.load(match("I", "DE", 1, 3))
		r.to("H")
		i := r.mark()
		r.ask("swap")
		m := r.expect(i, "apparatus/fencers", app("fencers"))
		for _, s := range [][2]string{{"left", "right"}, {"right", "left"}} {
			var want any
			b, _ := json.Marshal(fencers[map[string]int{"left": 1, "right": 3}[s[1]]])
			json.Unmarshal(b, &want)
			if got := at(m.f, s[0]); !reflect.DeepEqual(got, want) {
				g, _ := json.Marshal(got)
				fail("%s is %s, software's %s was %s", s[0], g, s[1], b)
			}
		}
	}},
	{"24", "Halt, RESET: score, cards, priority, P-cards, passivity timer and period reset; format and match kept", false, func(r *runner) {
		r.load(match("I", "DE", 2, 3))
		r.to("H")
		r.send("software", "score", score(3, 2, true, 1, "L"))
		r.send("software", "uw2f", O{"time_ms", 20000, "time", "0:20", "right", O{"p_card", 1}, "left", O{"p_card", 0}})
		r.becomes("score", "3:2", is("left.score", 3))
		i := r.mark()
		r.press("RESET")
		r.becomes("score", "0:0, no cards, no priority", all(is("left.score", 0), is("right.score", 0), is("left.yellow_card", false),
			is("right.red_cards", 0), is("priority", "N")))
		r.becomes("uw2f", "0:00 and no P-cards", func(m msg) bool {
			return (is("time_ms", 0)(m) || is("time", "0:00")(m)) && is("right.p_card", 0)(m) && is("left.p_card", 0)(m)
		})
		r.becomes("match", "round 1 of 3, match 12", all(is("round", 1), is("periods", 3), is("match", 12), is("weapon", "E")))
		r.becomes("clock", "stopped", is("running", false))
		r.never(i, "the state changed", reacted("H"))
	}},
	{"25.3", "Halt, stopwatch started: state F", false, func(r *runner) {
		r.to("H")
		r.send("software", "clock", O{"running", false, "time_ms", 180000, "time", "3:00"})
		i := r.mark()
		r.ask("start")
		r.expect(i, "apparatus/state F", all(app("state"), is("state", "F")))
		r.expect(i, "apparatus/clock with running true", all(app("clock"), is("running", true)))
	}},
	{"25.6", "the running stopwatch is published once per second", false, func(r *runner) {
		if n := len(ticks(r)); n < 3 {
			fail("%d apparatus/clock messages in 3.5 s", n)
		}
	}},
	{"25.6", "and not more often than that", true, func(r *runner) {
		if n := len(ticks(r)); n > 5 {
			fail("%d apparatus/clock messages in 3.5 s", n)
		}
	}},

	// ---- Fencing
	ignored("25.3", "F", "BEGIN is", func(r *runner) { r.press("BEGIN") }),
	ignored("25.3", "F", "END is", func(r *runner) { r.press("END") }),
	ignored("25.8", "F", "ACK and NAK are", ackNak),
	{"25.3", "Fencing, remote HALT: the stopwatch stops and the state is H", false, func(r *runner) {
		r.to("F")
		i := r.mark()
		r.control("remote", "HALT")
		r.expect(i, "apparatus/state H", all(app("state"), is("state", "H")))
		r.becomes("clock", "stopped", is("running", false))
	}},
	{"25.3", "Fencing, stopwatch stopped on the apparatus: state H", false, func(r *runner) {
		r.to("F")
		i := r.mark()
		r.ask("halt")
		r.expect(i, "apparatus/state H", all(app("state"), is("state", "H")))
		r.becomes("clock", "stopped", is("running", false))
	}},
	{"25.3", "Fencing, RESET: state H", false, func(r *runner) {
		r.to("F")
		i := r.mark()
		r.press("RESET")
		r.expect(i, "apparatus/state H", all(app("state"), is("state", "H")))
	}},
	{"25.3", "Halt, END: publishes END and state E", false, func(r *runner) {
		r.to("H")
		i := r.mark()
		r.end(func() { i = r.mark(); r.press("END") })
		r.expect(i, "apparatus/control END", all(app("control"), is("command", "END")))
		r.expect(i, "apparatus/state E", all(app("state"), is("state", "E")))
	}},
	{"24", "remote/control VALIDATE is taken as END", true, func(r *runner) {
		r.to("W")
		r.to("H")
		i := r.mark()
		r.end(func() { i = r.mark(); r.control("remote", "VALIDATE") })
		r.expect(i, "apparatus/state E", all(app("state"), is("state", "E")))
	}},

	// ---- Ending
	{"25.8", "Ending: the stopwatch cannot be started", false, func(r *runner) {
		r.to("E")
		i := r.mark()
		r.ask("start")
		r.never(i, "the stopwatch started", func(m msg) bool {
			return reacted("E")(m) || app("clock")(m) && is("running", true)(m)
		})
	}},
	ignored("25.3", "E", "BEGIN is", func(r *runner) { r.press("BEGIN") }),
	{"25.3", "Ending: RESET is ignored", false, func(r *runner) {
		r.to("E")
		i := r.mark()
		r.press("RESET")
		r.never(i, "the apparatus reacted", func(m msg) bool { return reacted("E")(m) || app("score")(m) && !is("left.score", 5)(m) })
	}},
	ignored("25.3", "E", "remote HALT is", func(r *runner) { r.control("remote", "HALT") }),
	{"29.4", "Ending: a command it does not know is ignored", true, func(r *runner) {
		r.to("E")
		i := r.mark()
		r.control("software", "X_CONFORMANCE_UNKNOWN")
		r.never(i, "the apparatus reacted", reacted("E"))
	}},
	{"25.8", "Ending, END again: publishes END again and no apparatus/state", false, func(r *runner) {
		r.to("E")
		i := r.mark()
		r.press("END")
		r.expect(i, "apparatus/control END", all(app("control"), is("command", "END")))
		r.never(i, "a state message", app("state"))
	}},
	{"25.8", "Ending, NAK: state H, the rest stays as it is, and END is not sent again", false, func(r *runner) {
		r.to("E")
		before, clock := r.last("score"), r.last("clock")
		i := r.mark()
		r.control("software", "NAK", "reason", "tied_score")
		r.expect(i, "apparatus/state H", all(app("state"), is("state", "H")))
		time.Sleep(2 * r.quiet)
		r.never(i, "the apparatus did more than go to Halt", func(m msg) bool {
			return reacted("H")(m) || app("clock")(m) && is("running", true)(m)
		})
		if after := r.last("score"); before != nil && !reflect.DeepEqual(strip(before.f), strip(after.f)) {
			fail("the score changed from %s to %s", before.raw, after.raw)
		}
		if after := r.last("clock"); clock != nil && at(clock.f, "time_ms") != at(after.f, "time_ms") {
			fail("the clock changed from %s to %s", clock.raw, after.raw)
		}
	}},
	{"24", "a NAK with a reason the apparatus does not know is handled the same: state H", false, func(r *runner) {
		r.to("E")
		i := r.mark()
		r.control("software", "NAK", "reason", "x_conformance_unknown", "message", "conformance test")
		r.expect(i, "apparatus/state H", all(app("state"), is("state", "H")))
	}},
	{"25.8", "Ending, ACK: state W", false, func(r *runner) {
		r.to("E")
		i := r.mark()
		r.control("software", "ACK")
		r.expect(i, "apparatus/state W", all(app("state"), is("state", "W")))
	}},

	// ---- Pause
	{"25.3", "a period ends and a break follows: state P", false, func(r *runner) { r.to("W"); r.pause() }},
	{"25.3", "Pause, remote HALT: the state stays P", false, func(r *runner) {
		r.pause()
		i := r.mark()
		r.control("remote", "HALT")
		r.never(i, "the apparatus left Pause", reacted("P"))
	}},
	ignored("25.3", "P", "END is", func(r *runner) { r.press("END") }),
	ignored("25.3", "P", "BEGIN is", func(r *runner) { r.press("BEGIN") }),
	ignored("25.8", "P", "ACK and NAK are", ackNak),
	{"25.3", "Pause, RESET: state H", false, func(r *runner) {
		r.pause()
		i := r.mark()
		r.press("RESET")
		r.expect(i, "apparatus/state H", all(app("state"), is("state", "H")))
	}},

	// ---- losing the connection, and rebooting during a bout
	{"4.5", "after a lost connection the apparatus republishes its retained topics", false, func(r *runner) {
		r.to("H")
		rebootAt = r.mark()
		if r.local == nil {
			r.ask("drop")
		} else {
			for _, c := range r.local.Clients.GetAll() {
				if c.Properties.Will.TopicName == r.topic("apparatus", "connection") {
					c.Stop(fmt.Errorf("conformance: connection dropped"))
				}
			}
		}
		if r.find(rebootAt, r.slow, all(app("connection"), is("online", true))) == nil {
			fail("no apparatus/connection with online true within %v", r.slow)
		}
		r.republished(rebootAt)
		if s := r.state(); s != "H" {
			fail("it came back in state %s, it was in H", s)
		}
	}},
	{"27.4", "after a lost connection the first QoS 1 message is apparatus/connection with online true", false, func(r *runner) {
		r.firstQoS1(rebootAt)
	}},
	{"4.5", "reboot during a bout: the apparatus starts in Waiting", false, func(r *runner) {
		r.to("H")
		i := r.mark()
		r.ask("off")
		r.find(i, r.slow, all(app("connection"), is("online", false)))
		rebootAt = r.mark()
		r.powerOn(rebootAt)
		m := r.find(rebootAt, r.slow, app("state"))
		if m == nil || at(m.f, "state") != "W" {
			fail("the first apparatus/state after power-on: %v", m)
		}
	}},
	{"4.5", "and does not resume an Active state by itself", false, func(r *runner) {
		time.Sleep(r.timeout)
		for _, m := range r.since(rebootAt) {
			if app("state")(m) && !is("state", "W")(m) || app("clock")(m) && is("running", true)(m) {
				fail("%s %s", m.topic, m.raw)
			}
		}
	}},

	// ---- every message of the run
	{"5", "every apparatus topic is openpiste/{piste_id}/apparatus/{message_type}", false, each(func(m msg) string {
		if strings.Contains(m.typ, "/") || m.typ == "" {
			return "has more or fewer than four segments"
		}
		return ""
	})},
	{"29.1", `every message has protocol "OPP2" and a major.minor version`, false, each(func(m msg) string {
		v, _ := at(m.f, "version").(string)
		if at(m.f, "protocol") != "OPP2" || !regexp.MustCompile(`^\d+\.\d+$`).MatchString(v) {
			return "does not"
		}
		return ""
	})},
	{"7", "seq is on every QoS 1 message and on no QoS 0 message", false, each(func(m msg) string {
		_, has := m.f["seq"]
		if has != (m.qos > 0) {
			return fmt.Sprintf("at QoS %d", m.qos)
		}
		return ""
	})},
	{"27.2", "seq rises with every QoS 1 message and restarts only at a reboot", false, func(r *runner) {
		l, boot, lastSeq, lastRaw := r.since(0), 0, int64(-1), ""
		for i, m := range l {
			if boot < len(r.boots) && i >= r.boots[boot] {
				boot, lastSeq = boot+1, -1
			}
			if n, ok := integer(at(m.f, "seq")); ok && real(m) {
				if n <= lastSeq {
					fail("%s %s came after %s", m.topic, m.raw, lastRaw)
				}
				lastSeq, lastRaw = n, m.raw
			}
		}
	}},
	{"28.3", "ts has flag 0x00 with UTC now, or flag 0x01", false, each(func(m msg) string {
		v, has := m.f["ts"]
		if !has {
			return ""
		}
		ts, err := strconv.ParseUint(fmt.Sprint(v), 10, 64)
		ms := int64(ts & (1<<56 - 1))
		switch {
		case err != nil:
			return "ts is not an unsigned integer"
		case ts>>56 > 1:
			return fmt.Sprintf("ts has flag 0x%02x", ts>>56)
		case ts>>56 == 0 && (ms < m.at.UnixMilli()-600000 || ms > m.at.UnixMilli()+600000):
			return fmt.Sprintf("ts is %s, received at %s", time.UnixMilli(ms).UTC().Format(time.RFC3339), m.at.UTC().Format(time.RFC3339))
		}
		return ""
	})},
	{"7", "ts is on every QoS 0 message, on control and on lights", false, each(func(m msg) string {
		if _, has := m.f["ts"]; !has && (m.qos == 0 || m.typ == "control" || m.typ == "lights") {
			return "has no ts"
		}
		return ""
	})},
	{"4.4", "QoS 0 for clock, blade_contact and contacts, QoS 1 for the rest", false, each(func(m msg) string {
		want, known := map[string]byte{"connection": 1, "lights": 1, "clock": 0, "blade_contact": 0, "contacts": 0, "score": 1, "state": 1,
			"fencers": 1, "match": 1, "uw2f": 1, "medical": 1, "video_review": 1, "control": 1, "capabilities": 1}[m.typ]
		if known && m.qos != want {
			return fmt.Sprintf("at QoS %d", m.qos)
		}
		return ""
	})},
	{"4.5", "the state topics are retained; control, blade_contact and contacts are not", false, func(r *runner) {
		held := r.retained()
		var wrong []string
		for _, t := range append([]string{"connection"}, stateTopics...) {
			if _, ok := held["apparatus/"+t]; !ok {
				wrong = append(wrong, "apparatus/"+t+" is not retained")
			}
		}
		for _, t := range []string{"control", "blade_contact", "contacts"} {
			if _, ok := held["apparatus/"+t]; ok {
				wrong = append(wrong, "apparatus/"+t+" is retained")
			}
		}
		if wrong != nil {
			fail("%s", strings.Join(wrong, ", "))
		}
	}},
	fields("8", "connection", true, "online:b", "device:s?", "fw_version:s?"),
	fields("10", "lights", true, "right.green:b", "right.white:b", "left.red:b", "left.white:b"),
	fields("11", "clock", true, "running:b", "time_ms:i", "time:s"),
	{"11", `time is "M:SS" or "M:SS.cc", with hundredths below ten seconds`, false, each(func(m msg) string {
		t, _ := at(m.f, "time").(string)
		ms, _ := integer(at(m.f, "time_ms"))
		if m.typ != "clock" && m.typ != "uw2f" || m.typ == "uw2f" && t == "" {
			return ""
		}
		if !regexp.MustCompile(`^\d+:[0-5]\d(\.\d\d)?$`).MatchString(t) || m.typ == "clock" && ms > 0 && ms < 10000 && !strings.Contains(t, ".") {
			return "is not"
		}
		return ""
	})},
	fields("13", "score", true, "right.score:i", "right.status:s", "right.yellow_card:b", "right.red_cards:i", "right.black_card:b",
		"right.round_score:i?", "left.score:i", "left.status:s", "left.yellow_card:b", "left.red_cards:i", "left.black_card:b",
		"left.round_score:i?", "priority:s"),
	{"13", "status, red_cards and priority have defined values", false, each(func(m msg) string {
		if m.typ != "score" {
			return ""
		}
		for _, side := range []string{"left", "right"} {
			n, _ := integer(at(m.f, side+".red_cards"))
			if !strings.Contains(" U V D A E DNS ", fmt.Sprintf(" %v ", at(m.f, side+".status"))) || n < 0 || n > 9 {
				return "has a " + side + " status or red_cards outside the table"
			}
		}
		if !strings.Contains(" N R L ", fmt.Sprintf(" %v ", at(m.f, "priority"))) {
			return "has a priority outside the table"
		}
		return ""
	})},
	fields("14", "state", true, "state:s"),
	fields("15", "fencers", false, "left.fencer.id:s?", "left.fencer.name:s?", "left.fencer.nation:s?", "right.fencer.id:s?",
		"right.fencer.name:s?", "right.fencer.nation:s?"),
	fields("16", "match", true, "weapon:s", "type:s", "competition:s", "phase_type:s", "phase:s", "poule:s", "match:i", "round:i", "periods:i"),
	fields("19", "uw2f", true, "time_ms:i?", "time:s?", "right.p_card:i", "left.p_card:i"),
	fields("24", "control", true, "command:s", "side:s?", "duration:i?"),
	fields("12.1", "blade_contact", false, "active:b"),
	fields("12.2", "contacts", false, "type:s", "side:s", "active:b"),
	fields("20", "medical", false, "active:b", "side:s"),
}

// real is true for what the apparatus itself published in this run: not a
// replay of a retained message, and not the broker's will.
func real(m msg) bool {
	return m.pub == "apparatus" && !m.retained && !(m.typ == "connection" && at(m.f, "online") == false)
}

// each makes a case that holds every message of the run to one rule.
func each(rule func(msg) string) func(r *runner) {
	return func(r *runner) {
		for _, m := range r.since(0) {
			if real(m) {
				if why := rule(m); why != "" {
					fail("%s %s %s", m.topic, m.raw, why)
				}
			}
		}
	}
}

func integer(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

// fields makes a case from a message's field table: path:kind, kind b, i or s, ? for optional.
func fields(sec, typ string, required bool, specs ...string) tcase {
	return tcase{sec, "apparatus/" + typ + " has its mandatory fields with the right JSON types", false, func(r *runner) {
		seen := false
		for _, m := range r.since(0) {
			if !real(m) || m.typ != typ {
				continue
			}
			seen = true
			for _, s := range specs {
				path, kind, _ := strings.Cut(s, ":")
				v := at(m.f, path)
				ok := v == nil && strings.HasSuffix(kind, "?")
				switch kind[0] {
				case 'b':
					_, is := v.(bool)
					ok = ok || is
				case 'i':
					_, is := integer(v)
					ok = ok || is
				case 's':
					_, is := v.(string)
					ok = ok || is
				}
				if !ok {
					fail("%s is %v in %s", path, v, m.raw)
				}
			}
			if typ == "uw2f" && at(m.f, "time_ms") == nil && at(m.f, "time") == nil {
				fail("neither time_ms nor time in %s", m.raw)
			}
			for _, side := range []string{"left", "right"} {
				if n, ok := at(m.f, side+".fencer.nation").(string); typ == "fencers" && ok && n != "" && !regexp.MustCompile(`^[A-Z]{3}$`).MatchString(n) {
					fail("nation %q in %s", n, m.raw)
				}
			}
		}
		if !seen && required {
			fail("the apparatus never published it")
		}
		if !seen {
			skip("the apparatus never published it")
		}
	}}
}

// ticks counts the stopwatch's publications over three and a half seconds of Fencing.
func ticks(r *runner) []msg {
	if tickCache == nil {
		r.to("F")
		time.Sleep(300 * time.Millisecond) // past the publication for the start itself
		i := r.mark()
		time.Sleep(3500 * time.Millisecond)
		for _, m := range r.since(i) {
			if app("clock")(m) {
				tickCache = append(tickCache, m)
			}
		}
		if tickCache == nil {
			tickCache = []msg{}
		}
	}
	return tickCache
}

var tickCache []msg

// strip drops seq, so two payloads can be compared for what they say.
func strip(f map[string]any) map[string]any {
	out := maps.Clone(f)
	delete(out, "seq")
	return out
}
