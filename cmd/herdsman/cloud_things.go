package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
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
	"people":       {cloudPeopleHelp, runCloudPeople},
	"projects":     {cloudProjectsHelp, runCloudProjects},
	"members":      {cloudMembersHelp, runCloudMembers},
	"repositories": {cloudRepositoriesHelp, runCloudRepositories},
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

var orderID = regexp.MustCompile(`^[A-Za-z0-9_.:/-]{1,64}$`)

// errUnknownEnd says that nobody knows whether the Cloud did what it was asked.
var errUnknownEnd = errors.New("it is not known whether the Cloud did it")

// orderTries is how often an order goes out when its answer is lost.
const orderTries = 3

// order sends a change. While no answer of the Cloud comes back, it sends the same again:
// send has the order's id in it, so nothing is done twice.
func (d cloudDoor) order(ctx context.Context, send func(context.Context) (*cloudv1beta1.Change, error)) (safe bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, cloudCallLimit)
	defer cancel()
	for try := 1; ; try++ {
		change, err := send(ctx)
		if err == nil {
			return change.GetSafe(), nil
		}
		_, notRunning := errors.AsType[*rpc.NotRunningError](err)
		if notRunning && try == 1 {
			return false, err // It never went out.
		}
		// An order can take away the rights or the sign-in of whoever gave it. When its answer
		// is lost, the next try is refused, here or in the daemon, which tries again too. The
		// daemon also refuses a try, without a code, when another sign-in counts by then.
		code := cloudCode(err)
		refused := refusedByCloud(err)
		lost := code == "not_signed_in" || try > 1 && refused && (code == "denied" || code == "")
		if refused && !lost {
			return false, err
		}
		if lost || try == orderTries || ctx.Err() != nil {
			return false, fmt.Errorf("%w: %s", errUnknownEnd, cloudWords(err))
		}
		select {
		case <-time.After(d.wait):
		case <-ctx.Done():
		}
	}
}

// carryOut sends an order under one id, a new one unless operation is an earlier one's.
// again is the command that gives the same order, and refusals are better words for what
// the Cloud says to it, by its code. failure is empty when the order was done.
func (d cloudDoor) carryOut(ctx context.Context, operation, again string, refusals map[string]string, send func(ctx context.Context, operation string) (*cloudv1beta1.Change, error)) (id string, safe bool, failure string) {
	if operation == "" {
		operation = newOrderID()
	}
	safe, err := d.order(ctx, func(ctx context.Context) (*cloudv1beta1.Change, error) { return send(ctx, operation) })
	switch {
	case errors.Is(err, errUnknownEnd):
		failure = fmt.Sprintf("%v. Ask again with the same order, which is done once at most:\n  herdsman %s --operation %s", err, again, operation)
	case err != nil:
		if failure = refusals[cloudCode(err)]; failure == "" {
			failure = cloudWords(err)
		}
	}
	return operation, safe, failure
}

// notSafeYet is for a change that only the Cloud's server has.
const notSafeYet = "herdsman: it counts from now on. The Cloud does not say yet that it is also kept outside its server, so an older copy of its database would not have it."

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
		return "nobody is signed in to a Cloud, or the sign-in has ended. Sign in with: herdsman cloud login --address <url>"
	case "last_platform_admin":
		return "this is the last admin of the Cloud, and one has to stay. Make somebody else an admin first: herdsman cloud people make-admin <email>"
	case "still_admin":
		return "this person is an admin of the project. Take that away first: herdsman cloud members dismiss-admin <email|id> --project <name|id>"
	}
	if failure, ok := errors.AsType[*rpc.Error](err); ok && failure.Message != "" {
		return printable(failure.Message)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "it took too long, so it was stopped"
	}
	return printable(err.Error())
}

// signedInAs says where the person is signed in and as whom.
func signedInAs(ctx context.Context, service daemonv1beta1.CloudLinkService) (address, email string, err error) {
	ctx, cancel := context.WithTimeout(ctx, cloudCallLimit)
	defer cancel()
	got, err := service.WhoAmI(ctx, &daemonv1beta1.WhoAmIRequest{})
	return got.GetLink().GetAddress(), got.GetLink().GetEmail(), err
}

// parseCloudThing reads the flags of one of these commands from both sides of its words.
func parseCloudThing(name string, args []string, define func(*flag.FlagSet)) (words []string, err error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // Its messages repeat what was given, which could be a secret.
	define(fs)
	return parseInterspersed(fs, args)
}
