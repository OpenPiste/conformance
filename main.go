// A conformance runner for OPP2 scoring apparatus. It connects to an MQTT
// broker, plays the software and a remote control, and checks what the
// apparatus on one piste does against OpenPiste Protocol Level 2.
//
// Every case in cases.go is written from the text of the specification and
// names the section it checks. A failed MUST is a FAIL and a failed SHOULD is
// a WARN. A plain statement of what the apparatus does, such as a row of the
// Section 25.3 table or an M in a field table, counts as a MUST.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	broker "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
)

// The specification the cases were written from.
const spec = "OpenPiste/protocols docs/level2.md at f866f9d (14 December 2026), OPP2 version 1.0"

type msg struct {
	pub, typ string // the topic's publisher and message type segments
	topic    string
	qos      byte
	retained bool // a replay of what the broker held, not a fresh publication
	at       time.Time
	raw      string
	f        map[string]any // the payload, if it is a JSON object
}

type runner struct {
	piste   string
	url     string
	c       paho.Client
	local   *broker.Server
	mu      sync.Mutex
	log     []msg
	boots   []int // log positions where the operator switched the apparatus on
	seq     map[string]uint32
	timeout time.Duration
	quiet   time.Duration
	slow    time.Duration
	manual  map[string]bool
	in      *bufio.Reader
	dead    bool
	sent    map[string]O // the last software message of each type
}

// O is a JSON object that keeps its keys in order: key, value, key, value.
type O []any

func (o O) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i := 0; i < len(o); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(o[i])
		v, err := json.Marshal(o[i+1])
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

type failure string
type skipped string

func fail(f string, a ...any) { panic(failure(fmt.Sprintf(f, a...))) }
func skip(f string, a ...any) { panic(skipped(fmt.Sprintf(f, a...))) }

func (r *runner) topic(pub, typ string) string { return "openpiste/" + r.piste + "/" + pub + "/" + typ }

func (r *runner) connect(id string, will bool, on func(msg)) paho.Client {
	o := paho.NewClientOptions().AddBroker(r.url).SetClientID(id).SetAutoReconnect(false).SetOrderMatters(true)
	if will {
		o.SetWill(r.topic("software", "connection"), `{"online": false}`, 1, true)
	}
	c := paho.NewClient(o)
	if t := c.Connect(); !t.WaitTimeout(5*time.Second) || t.Error() != nil {
		fmt.Fprintln(os.Stderr, "cannot reach the broker at", r.url, t.Error())
		os.Exit(2)
	}
	// QoS 2, so each message arrives with the QoS its publisher gave it.
	c.Subscribe("openpiste/"+r.piste+"/#", 2, func(_ paho.Client, m paho.Message) {
		parts := strings.Split(m.Topic(), "/")
		if len(m.Payload()) == 0 {
			return // a retained topic being deleted
		}
		x := msg{topic: m.Topic(), qos: m.Qos(), retained: m.Retained(), at: time.Now(), raw: string(m.Payload())}
		if len(parts) >= 4 {
			x.pub, x.typ = parts[2], strings.Join(parts[3:], "/")
		}
		d := json.NewDecoder(bytes.NewReader(m.Payload()))
		d.UseNumber()
		d.Decode(&x.f)
		on(x)
	}).Wait()
	return c
}

// retained returns what the broker holds for the piste.
func (r *runner) retained() map[string]msg {
	var mu sync.Mutex
	got := map[string]msg{}
	c := r.connect("opp2-conformance-probe", false, func(m msg) { mu.Lock(); got[m.pub+"/"+m.typ] = m; mu.Unlock() })
	time.Sleep(r.quiet)
	c.Disconnect(100)
	mu.Lock()
	defer mu.Unlock()
	return got
}

func (r *runner) mark() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.log) }

func (r *runner) since(i int) []msg {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]msg(nil), r.log[i:]...)
}

func app(typ string) func(msg) bool {
	return func(m msg) bool { return m.pub == "apparatus" && m.typ == typ }
}

func both(a, b func(msg) bool) func(msg) bool { return func(m msg) bool { return a(m) && b(m) } }

func is(path string, want any) func(msg) bool {
	return func(m msg) bool { return fmt.Sprint(at(m.f, path)) == fmt.Sprint(want) }
}

// find returns the first message from position i on that p accepts, waiting up to d for it.
func (r *runner) find(i int, d time.Duration, p func(msg) bool) *msg {
	for end := time.Now().Add(d); ; time.Sleep(5 * time.Millisecond) {
		for _, m := range r.since(i) {
			if p(m) {
				return &m
			}
		}
		if time.Now().After(end) {
			return nil
		}
	}
}

func (r *runner) expect(i int, what string, p func(msg) bool) msg {
	m := r.find(i, r.timeout, p)
	if m == nil {
		fail("no %s within %v", what, r.timeout)
	}
	return *m
}

// never fails if p accepts a message in the quiet time after position i.
func (r *runner) never(i int, what string, p func(msg) bool) {
	time.Sleep(r.quiet)
	for _, m := range r.since(i) {
		if p(m) {
			fail("%s: %s %s", what, m.topic, m.raw)
		}
	}
}

// last is the newest apparatus message of a type.
func (r *runner) last(typ string) *msg {
	l := r.since(0)
	for i := len(l) - 1; i >= 0; i-- {
		if app(typ)(l[i]) {
			return &l[i]
		}
	}
	return nil
}

func (r *runner) state() string {
	if m := r.last("state"); m != nil {
		return fmt.Sprint(at(m.f, "state"))
	}
	return ""
}

// at reads a dotted path out of a payload.
func at(f map[string]any, path string) any {
	var v any = f
	for _, k := range strings.Split(path, ".") {
		o, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = o[k]
	}
	return v
}

// send publishes a Level 2 message as software or as a remote: QoS 1, and
// retained only for software/connection.
func (r *runner) send(pub, typ string, body O) {
	r.seq[pub]++
	p := O{"protocol", "OPP2", "version", "1.0", "seq", r.seq[pub]}
	if typ == "control" || typ == "clock" {
		p = append(p, "ts", time.Now().UnixMilli())
	}
	for i := 0; i < len(body); i += 2 {
		if body[i] == "version" {
			p[3] = body[i+1]
		} else {
			p = append(p, body[i], body[i+1])
		}
	}
	b, _ := json.Marshal(p)
	r.c.Publish(r.topic(pub, typ), 1, typ == "connection", b).Wait()
	if pub == "software" {
		r.sent[typ] = body
	}
}

func (r *runner) control(pub, command string, more ...any) {
	r.send(pub, "control", append(O{"command", command}, more...))
}

// The operator's hands. Each action has a fixed name so a harness can act on it.
var actions = map[string]string{
	"on":         "switch the apparatus on (or leave it on)",
	"off":        "cut the apparatus's power",
	"begin":      "press BEGIN on the apparatus",
	"halt":       "stop the stopwatch on the apparatus",
	"reset":      "press RESET on the apparatus",
	"end":        "press END on the apparatus",
	"start":      "start the stopwatch on the apparatus",
	"next":       "press NEXT on the apparatus",
	"prev":       "press PREV on the apparatus",
	"point-left": "give the left fencer one point on the apparatus",
	"hit-left":   "make a valid hit for the left fencer (red lamp)",
	"swap":       "swap the fencers' sides on the apparatus",
	"drop":       "break the apparatus's network link for ten seconds, then restore it",
}

// ask has the operator do something. Enter means done, "skip" means it cannot be done.
func (r *runner) ask(action string) {
	fmt.Printf(">> %s: %s, then press Enter (or type skip)\n", action, actions[action])
	line, err := r.in.ReadString('\n')
	if err != nil {
		fail("nobody at the apparatus to %s", actions[action])
	}
	if strings.TrimSpace(line) == "skip" {
		skip("the operator could not %s", actions[action])
	}
	if action == "on" {
		r.boots = append(r.boots, r.mark())
	}
}

// press does what a button on the apparatus does: over remote/control where
// Section 24 has the command, unless -manual names it, and else by hand.
func (r *runner) press(command string) {
	switch command {
	case "BEGIN", "HALT", "RESET", "END":
		if !r.manual[command] {
			r.control("remote", command)
			return
		}
	}
	r.ask(strings.ToLower(command))
}

// to brings the apparatus to a state by the transitions of Section 25.3.
func (r *runner) to(want string) {
	for hop := 0; hop < 5; hop++ {
		s, i := r.state(), r.mark()
		switch {
		case s == want:
			return
		case s == "W":
			r.press("BEGIN")
		case s == "H" && want == "F":
			r.ask("start")
		case s == "H":
			r.end(func() { r.press("END") })
		case s == "E" && want == "W":
			r.control("software", "ACK")
		case s == "E":
			r.control("software", "NAK", "reason", "other")
		case s == "F":
			r.press("HALT")
		case s == "P":
			r.press("RESET")
		default:
			fail("blocked: the apparatus has published no state")
		}
		if r.find(i, r.timeout, app("state")) == nil {
			fail("blocked: could not leave state %s on the way to %s", s, want)
		}
	}
	fail("blocked: could not reach state %s", want)
}

func main() {
	r := &runner{seq: map[string]uint32{}, manual: map[string]bool{}, sent: map[string]O{}, in: bufio.NewReader(os.Stdin)}
	flag.StringVar(&r.piste, "piste", "", "the piste identifier the apparatus is set to")
	flag.StringVar(&r.url, "broker", "tcp://127.0.0.1:1883", "the MQTT broker")
	embed := flag.String("embed", "", "start a broker of our own on this address (for example :1883) and use it")
	manual := flag.String("manual", "", "remote/control commands to do by hand instead, for example END,RESET")
	list := flag.Bool("list", false, "list the cases and stop")
	trace := flag.Bool("trace", false, "print every message on the piste to stderr")
	flag.DurationVar(&r.timeout, "timeout", 3*time.Second, "how long the apparatus has to react")
	flag.DurationVar(&r.quiet, "quiet", 700*time.Millisecond, "how long to watch that nothing happens")
	flag.DurationVar(&r.slow, "slow", 30*time.Second, "how long the apparatus has to boot, and the broker to notice that it is gone")
	flag.Parse()
	if *list {
		for _, c := range cases {
			fmt.Printf("%s  %s %s: %s\n", map[bool]string{false: "MUST  ", true: "SHOULD"}[c.should], c.sec, sections[c.sec], c.title)
		}
		return
	}
	if r.piste == "" {
		fmt.Fprintln(os.Stderr, "usage: conformance -piste <id> [-broker tcp://host:1883 | -embed :1883] [-manual END,RESET]")
		os.Exit(2)
	}
	for _, c := range strings.Split(strings.ToUpper(*manual), ",") {
		r.manual[c] = true
	}
	if *embed != "" {
		r.local = broker.New(&broker.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		r.local.AddHook(new(auth.AllowHook), nil)
		if err := errors.Join(r.local.AddListener(listeners.NewTCP(listeners.Config{ID: "tcp", Address: *embed})), r.local.Serve()); err != nil {
			fmt.Fprintln(os.Stderr, "cannot start a broker on", *embed, err)
			os.Exit(2)
		}
		host := *embed
		if strings.HasPrefix(host, ":") {
			host = "127.0.0.1" + host
		}
		r.url = "tcp://" + host
	}
	r.c = r.connect("opp2-conformance-"+strconv.FormatInt(time.Now().Unix(), 36), true, func(m msg) {
		if *trace {
			fmt.Fprintf(os.Stderr, "   %s q%d %s\n", m.topic, m.qos, m.raw)
		}
		r.mu.Lock()
		r.log = append(r.log, m)
		r.mu.Unlock()
	})
	fmt.Printf("OPP2 apparatus conformance, piste %s on %s\nchecks %s\n", r.piste, r.url, spec)

	count := map[string]int{}
	for _, c := range cases {
		res, why := r.run(c)
		count[res]++
		if why != "" {
			why = " -- " + why
		}
		fmt.Printf("%-4s  %s %s: %s%s\n", res, c.sec, sections[c.sec], c.title, why)
	}
	r.c.Publish(r.topic("software", "connection"), 1, true, `{"online": false}`).Wait()
	r.c.Disconnect(200)
	fmt.Printf("%d cases: %d PASS, %d FAIL, %d WARN, %d SKIP\n", len(cases), count["PASS"], count["FAIL"], count["WARN"], count["SKIP"])
	if count["FAIL"] > 0 {
		os.Exit(1)
	}
}

func (r *runner) run(c tcase) (res, why string) {
	defer func() {
		switch p := recover().(type) {
		case nil:
		case skipped:
			res, why = "SKIP", string(p)
		case failure:
			res, why = "FAIL", string(p)
			if c.should && !strings.HasPrefix(why, "blocked") {
				res = "WARN"
			}
		default:
			panic(p)
		}
	}()
	if r.dead {
		fail("blocked: no apparatus on this piste")
	}
	c.run(r)
	return "PASS", ""
}
