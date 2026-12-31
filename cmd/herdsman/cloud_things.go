package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/approvals"
	"github.com/arafathusayn/herdsman/sdk/client"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// cloudThing is something in a Cloud that a person looks after with the commands
// "herdsman cloud <name> ...".
type cloudThing struct {
	help string
	run  func(ctx context.Context, d cloudDoor, args []string, stdout, stderr io.Writer) int
}

var cloudThings = map[string]cloudThing{
	"ai-tools":     {cloudAIToolsHelp, written(runCloudAITools)},
	"people":       {cloudPeopleHelp, written(runCloudPeople)},
	"projects":     {cloudProjectsHelp, written(runCloudProjects)},
	"members":      {cloudMembersHelp, written(runCloudMembers)},
	"repositories": {cloudRepositoriesHelp, written(runCloudRepositories)},
}

// withCloudThings adds them to the command for the Cloud.
func withCloudThings(c command) command {
	c.subHelp = maps.Clone(c.subHelp)
	for _, name := range slices.Sorted(maps.Keys(cloudThings)) {
		thing := cloudThings[name]
		c.help += "\n" + thing.help
		c.subHelp[name] = thing.help
	}
	others, help, known := c.run, c.help, c.subHelp
	c.run = func(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
		if len(args) == 0 || known[args[0]] == "" {
			fmt.Fprint(stderr, help)
			return 2
		}
		if thing, ok := cloudThings[args[0]]; ok {
			return thing.run(context.Background(), cloudDoor{dial: dialCloud, tty: openTTY, wait: time.Second}, args[1:], stdout, stderr)
		}
		return others(args, stdin, stdout, stderr)
	}
	return c
}

// dialCloud reaches the Cloud through the daemon, which alone has the session. The tests
// put another in its place.
var dialCloud = func() (client.Cloud, func(), error) { return client.DialCloud(client.Options{}) }

// cloudDoor is what these commands need from the machine.
type cloudDoor struct {
	dial func() (client.Cloud, func(), error)
	tty  func() (io.ReadWriteCloser, error)
	wait time.Duration // before an order goes out again
}

// ask puts a question to the person at the terminal. Only a typed yes is one.
func (d cloudDoor) ask(ctx context.Context, question string) error {
	tty, err := d.tty()
	if err != nil {
		return errors.New("there is no terminal to ask at, so nothing was done; --yes answers the question in a script")
	}
	defer tty.Close()
	type answer struct {
		yes bool
		err error
	}
	// A read of a terminal cannot be stopped, so it is left behind until the command ends.
	answers := make(chan answer, 1)
	go func() {
		yes, err := approvals.Ask(tty, tty, question)
		answers <- answer{yes, err}
	}()
	select {
	case got := <-answers:
		if got.err == nil && !got.yes {
			return errors.New("nothing was done")
		}
		return got.err
	case <-ctx.Done():
		return errors.New("stopped; nothing was done")
	}
}

// interruptibleCloud gives a context that ends with an interrupt. Each step of a command
// has a limit of its own, so that a person can think about a question.
func interruptibleCloud(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt)
}

// newOrderID names one order, so that the Cloud does it once however often it comes.
func newOrderID() string { return "op_" + strings.ToLower(rand.Text()) }

// orderName is the value of --operation. of comes from the daemon and stands for the Cloud,
// the person and the computer that the order began with, because the Cloud knows an id only
// together with these: for somebody else it would do the order anew.
type orderName struct{ id, of string }

var orderForm = regexp.MustCompile(`^([A-Za-z0-9_.:/-]{1,64})(?:@([0-9a-f]{1,64}))?$`)

func (o orderName) String() string {
	if o.of == "" {
		return o.id
	}
	return o.id + "@" + o.of
}

// Set implements flag.Value. An empty one is refused, because a script can have an empty
// variable there, and would give a new order.
func (o *orderName) Set(text string) error {
	parts := orderForm.FindStringSubmatch(text)
	if parts == nil {
		return errors.New("this is not the name of an order")
	}
	o.id, o.of = parts[1], parts[2]
	return nil
}

// begin comes before everything else of an order. It says who is signed in, and from then on
// the command is for this sign-in. It refuses an order that somebody else has begun, and
// names a new one.
func (d cloudDoor) begin(ctx context.Context, at client.Cloud, order orderName) (me *daemonv1beta1.CloudLink, named orderName, err error) {
	ctx, cancel := context.WithTimeout(ctx, cloudCallLimit)
	defer cancel()
	got, err := at.Link.WhoAmI(ctx, &daemonv1beta1.WhoAmIRequest{})
	me = got.GetLink()
	switch {
	case err != nil:
		return nil, order, hintOlderDaemon(err) // This call ends at the daemon.
	case me.GetState() != daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_IN:
		return nil, order, errors.New(signInFirst())
	case order.of != "" && order.of != me.GetOrdersOf():
		return nil, order, errors.New("this order was begun by another person, at another Cloud or on another computer, so nothing was sent. Only whoever began it there can give it again. To do the same as yourself, leave out --operation")
	case order.id == "":
		order.id = newOrderID()
	}
	order.of = me.GetOrdersOf()
	return me, order, nil
}

// errUnknownEnd says that nobody knows whether the Cloud did what it was asked.
var errUnknownEnd = errors.New("it is not known whether the Cloud did it")

// orderTries is how often an order goes out when its answer is lost.
const orderTries = 3

// order sends a change. While nobody knows whether it was done, it sends the same again: send
// has the order's id in it, so nothing is done twice. Once one try can have arrived, only a
// success ends the doubt. An order can take away the rights or the sign-in of whoever gave
// it, and then every later try is refused.
func (d cloudDoor) order(ctx context.Context, send func(context.Context) (*cloudv1beta1.Change, error)) (safe bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, cloudCallLimit)
	defer cancel()
	var doubt error // the first
	for try := 1; ; try++ {
		change, err := send(ctx)
		if err == nil && change != nil {
			return change.GetSafe(), nil
		}
		if err == nil {
			err = errors.New("the answer lacks what it has to have")
		}
		_, notRunning := errors.AsType[*rpc.NotRunningError](err)
		refused := notRunning || refusedByCloud(err)
		if refused && doubt == nil {
			return false, err
		}
		if doubt == nil {
			doubt = fmt.Errorf("%w: %s", errUnknownEnd, cloudWords(err))
		}
		// These two can pass. After any other refusal another try is of no use.
		if refused && !notRunning && !slices.Contains([]string{"too_many", "unavailable", "full", "closed"}, cloudCode(err)) {
			return false, fmt.Errorf("%w; then: %s", doubt, cloudWords(err))
		}
		if try == orderTries || ctx.Err() != nil {
			return false, doubt
		}
		select {
		case <-time.After(d.wait):
		case <-ctx.Done():
		}
	}
}

// againLine is the command that gives an order again. Each word is an id, or a text of the
// caller. It is empty when one of them cannot be shown and copied as it is.
func againLine(command string, words, options []string, order orderName) string {
	line := "herdsman " + command
	for i, word := range append(slices.Clone(words), options...) {
		if printable(word) != word {
			return ""
		}
		if i < len(words) && strings.HasPrefix(word, "-") {
			line += " --" // Only the word after it is no option then.
		}
		line += " " + shellWord(word)
	}
	return line + " --operation " + order.String()
}

// carryOut sends an order. again is the command that gives it once more, or empty, and
// refusals are better words for what the Cloud says to it, by its code. failure is empty
// when the order was done.
func (d cloudDoor) carryOut(ctx context.Context, order orderName, again string, refusals map[string]string, send func(ctx context.Context, operation string) (*cloudv1beta1.Change, error)) (safe bool, failure string) {
	safe, err := d.order(ctx, func(ctx context.Context) (*cloudv1beta1.Change, error) { return send(ctx, order.id) })
	switch {
	case err == nil:
	case errors.Is(err, errUnknownEnd) && again == "":
		failure = fmt.Sprintf("%v. Give the same order again with --operation %s, and it is done once at most", err, order)
	case errors.Is(err, errUnknownEnd):
		failure = fmt.Sprintf("%v. Ask again with the same order, which is done once at most:\n  %s", err, again)
	default:
		if failure = refusals[cloudCode(err)]; failure == "" {
			failure = cloudWords(err)
		}
	}
	return safe, failure
}

// recorded is the text for an order that was done. what says what the Cloud wrote down, and
// nothing about how it is now: every success can be the answer to an earlier try, and somebody
// else can have changed it since. see is the command that shows how it is.
func recorded(what string, repeated bool, see string) string {
	text := "The Cloud recorded " + what
	if repeated {
		text += "\nThat can be from before. See what counts now with: herdsman " + see
	}
	return text
}

// onlyThisTry puts before the failure of an order that was given again that it is about the
// new try alone. The first one can have been done, and can be why this one is refused.
func onlyThisTry(repeated bool, text string) string {
	if !repeated || strings.Contains(text, errUnknownEnd.Error()) {
		return text
	}
	return "on this attempt: " + text + "\nWhether the Cloud did the order before is still not known."
}

// exactID is what a person types, or what a line for them has, to name something by its id
// and nothing else.
const exactID = "id:"

// sameEmail compares as a Cloud does: only the letters of ASCII have two cases.
func sameEmail(a, b string) bool { return len(a) == len(b) && strings.EqualFold(a, b) }

// written runs a command whose output has to get to where it goes.
func written(run func(ctx context.Context, d cloudDoor, args []string, stdout, stderr io.Writer) int) func(context.Context, cloudDoor, []string, io.Writer, io.Writer) int {
	return func(ctx context.Context, d cloudDoor, args []string, stdout, stderr io.Writer) int {
		out := &sureWriter{to: stdout}
		code := run(ctx, d, args, out, stderr)
		if out.err != nil && code == 0 {
			fmt.Fprintln(stderr, "herdsman cloud: the output could not be written, so it is not whole. The Cloud did what was asked:", printable(out.err.Error()))
			return 1
		}
		return code
	}
}

// sureWriter remembers the first write that failed.
type sureWriter struct {
	to  io.Writer
	err error
}

func (w *sureWriter) Write(p []byte) (int, error) {
	n, err := w.to.Write(p)
	if w.err == nil {
		w.err = err
	}
	return n, err
}

// notSafeYet is for a change that only the Cloud's server has.
const notSafeYet = "herdsman: the Cloud does not say yet that this is also kept outside its server, so an older copy of its database would not have it."

// cloudOrderOptions is the help for the options that every order has.
const cloudOrderOptions = `  --operation <order>
      sends an earlier order again. The Cloud does an order once, however often
      it comes. When no answer came, the message has the whole command. The
      order is <id>@<owner>: copy all of it, from there or from "operation" in
      the JSON. Then it is refused for another person, computer or Cloud. An id
      alone, also "operation_id" in the JSON, is for the person, the computer
      and the Cloud of now, and when one of them has changed since, it can be
      done anew
  --json
      prints the result as one JSON object. "repeated" in it says only that
      --operation was given, which can also be for the first time
`

func signInFirst() string {
	return "nobody is signed in to a Cloud, or the sign-in has ended. Sign in with: " + daemonAdvice().SignIn()
}

// cloudPageSize is the most that a Cloud gives in one page.
const cloudPageSize = 500

// wholeList reads every page of a list. One that changes in between starts again.
func wholeList[T any](ctx context.Context, page func(ctx context.Context, token string) (rows []T, next string, err error)) ([]T, error) {
	ctx, cancel := context.WithTimeout(ctx, cloudCallLimit)
	defer cancel()
	for try := 1; ; try++ {
		all, err := onePass(ctx, page)
		if err == nil || try == orderTries || cloudCode(err) != "list_changed" {
			return all, err
		}
	}
}

func onePass[T any](ctx context.Context, page func(context.Context, string) ([]T, string, error)) (all []T, err error) {
	for token := ""; ; {
		rows, next, err := page(ctx, token)
		if err != nil {
			return nil, err
		}
		all = append(all, rows...)
		if next == "" {
			return all, nil
		}
		if next == token || len(rows) == 0 {
			return nil, errors.New("the Cloud's list does not end")
		}
		token = next
	}
}

// refusedByCloud says that nothing was done: the Cloud or the daemon said no.
func refusedByCloud(err error) bool {
	if cloudCode(err) != "" {
		return true
	}
	failure, ok := errors.AsType[*rpc.Error](err)
	return ok && (failure.Code == rpc.Unimplemented || failure.Code == rpc.PermissionDenied || failure.Code == rpc.FailedPrecondition)
}

// cloudCode is what the Cloud said about a call that failed, or empty when it said nothing.
func cloudCode(err error) string {
	var detail corev1.Error
	if failure, ok := errors.AsType[*rpc.Error](err); ok && failure.Detail(&detail) {
		return detail.GetCode()
	}
	return ""
}

// cloudWords is an error for a person, with what they can do about it.
func cloudWords(err error) string {
	switch cloudCode(err) {
	case "not_signed_in":
		return signInFirst()
	case "last_platform_admin":
		return "this is the last admin of the Cloud, and one has to stay. Make somebody else an admin first: herdsman cloud people make-admin <email>"
	case "still_admin":
		return "this person is an admin of the project. Take that away first: herdsman cloud members dismiss-admin <email|id> --project <name|id>"
	}
	return daemonWords(err)
}

// daemonWords is an error of a call to the daemon, without how the call was made. A Cloud or
// a proxy can have written a part of it.
func daemonWords(err error) string {
	if errors.Is(err, context.Canceled) {
		return "it was stopped"
	}
	if failure, ok := errors.AsType[*rpc.Error](err); ok && failure.Message != "" {
		return printable(failure.Message)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "it took too long, so it was stopped"
	}
	if call, ok := errors.AsType[*url.Error](err); ok { // Its text has the address inside.
		err = call.Err
	}
	return printable(err.Error())
}

// parseCloudThing reads the flags of one of these commands from both sides of its words.
func parseCloudThing(name string, args []string, define func(*flag.FlagSet)) (words []string, err error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // Its messages repeat what was given, which could be a secret.
	define(fs)
	return parseInterspersed(fs, args)
}
