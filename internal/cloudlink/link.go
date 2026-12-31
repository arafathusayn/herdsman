package cloudlink

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

const (
	// half is how long before the end of a session the daemon asks for another day.
	half = 12 * time.Hour
	// callLimit ends what waits for a Cloud. The SDK tries again within it.
	callLimit = time.Minute
	// A trouble is waited out, longer each time, because a keychain can show the person
	// a question at every try.
	firstWait   = time.Minute
	longestWait = 15 * time.Minute
	// mostOver is how many sign-ins can wait for their end at the Cloud. More only come
	// together when the keychain or the Cloud fails each time.
	mostOver = 8
	// tellLimit ends one try to tell the Cloud of a sign-out, with all that the SDK repeats.
	tellLimit = 15 * time.Second
)

// domainName is a plain name of an organisation's domain. A Cloud chooses it.
var domainName = regexp.MustCompile(`^[A-Za-z0-9-]{1,63}(\.[A-Za-z0-9-]{1,63}){1,8}$`)

// Link is the sign-in of this computer at a Cloud. It is safe for several goroutines.
//
// Each sign-in has a random id, a place in the keychain and a client of its own. Which one
// counts is in the note alone, and that changes in one step: a sign-in counts from the
// moment that the note names it, and a sign-out is done here from the moment that the note
// does not. Until the note names a new sign-in it is among those that have to be ended, so
// whatever stops it on the way, it is ended like one that was signed out.
type Link struct {
	ports  Ports
	ctx    context.Context // ends with Close
	cancel context.CancelFunc
	// background has the sign-ins and the upkeep that are under way.
	background sync.WaitGroup
	// turn is held while a session is begun, extended or ended at the Cloud. A sign-out
	// does not wait for it to count.
	turn turn

	mu      sync.Mutex
	closed  bool
	noted   bool // note is what the file has
	note    Note
	loose   bool              // the note is there, and may not last through a crash
	logins  map[string]*login // of the ids in the note, as far as they were needed
	attempt *attempt
	asked   uint64        // counts what is asked for: sign-ins and sign-outs
	working bool          // the upkeep runs
	next    time.Time     // no upkeep before it
	wait    time.Duration // after an upkeep that failed
}

// login is one sign-in.
type login struct {
	id     string
	slot   *slot
	client *cloud.Client
	ctx    context.Context // ends when it does not count any more
	cancel context.CancelFunc
	final  bool // the provider gives no new proof for it; guarded by Link.mu
}

// New prepares a Link. It reads and starts nothing.
func New(ports Ports) *Link {
	l := &Link{ports: ports, turn: make(turn, 1), logins: map[string]*login{}}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	return l
}

// Close ends what is under way and waits for it. The sign-in stays.
func (l *Link) Close() {
	l.mu.Lock()
	l.closed = true
	l.cancel()
	l.mu.Unlock()
	l.background.Wait()
}

// now is without the monotonic clock, which can stand still while the computer sleeps.
func (l *Link) now() time.Time { return l.ports.Now().Round(0) }

// look reads the note once, because nobody else writes it. The caller has l.mu.
func (l *Link) look() error {
	if l.closed {
		return ErrOvertaken
	}
	if l.noted {
		return nil
	}
	note, err := l.ports.Notes.Read()
	if err != nil {
		return fmt.Errorf("the note of the sign-in at a Cloud cannot be read: %w", err)
	}
	if !note.sound() {
		return errors.New("the note of the sign-in at a Cloud contradicts itself; without that file nobody is signed in")
	}
	l.note, l.noted = note, true
	return nil
}

func (l *Link) read() (Note, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.look()
	return l.note, err
}

// amend changes the note as it is now, or returns why it did not. The change happens as a
// whole or not at all, also when somebody else changes it at the same time. The end of ctx
// stops it until the last look of Notes.Write.
func (l *Link) amend(ctx context.Context, change func(*Note) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.look(); err != nil {
		return err
	}
	before, next := l.note.Login, l.note
	next.Over = slices.Clone(next.Over)
	if err := change(&next); err != nil {
		return err
	}
	if next.Login == "" && len(next.Over) == 0 {
		next.Address = ""
	}
	if next.same(l.note) {
		return nil
	}
	err := l.ports.Notes.Write(ctx, next)
	if err != nil {
		// It can be there all the same, and what is there is what counts.
		l.noted = false
		if fault := l.look(); fault != nil || !l.note.same(next) {
			l.loose = l.loose || fault != nil // It can be either of the two.
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return unwritten(err)
		}
	}
	l.note, l.loose = next, err != nil
	for id, lg := range l.logins {
		kept := id == next.Login || slices.Contains(next.Over, id)
		if !kept || id == before && id != next.Login {
			lg.cancel()
		}
		if !kept {
			delete(l.logins, id)
		}
	}
	l.next, l.wait = time.Time{}, 0
	return nil
}

func unwritten(err error) error {
	return &trouble{"the note of the sign-in at a Cloud cannot be written: " + err.Error(), err}
}

// ErrCanReturn is when a sign-out or a new sign-in counts, but may not last. It is the
// answer whatever the cause was.
var ErrCanReturn = errors.New("neither the note nor the keychain can be changed for good, so the sign-in of before can come back after a power cut; herdsman goes on with the clean-up, and herdsman cloud whoami says who is signed in")

// safe sees to it that a crash brings none of these ended sign-ins back: the note lasts, or
// their items are good for a sign-out only.
func (l *Link) safe(over []string) error {
	l.mu.Lock()
	loose := l.loose
	l.mu.Unlock()
	if !loose {
		return nil // Also when the daemon has stopped by now.
	}
	err := l.firm()
	if err == nil {
		return nil
	}
	for _, id := range over {
		lg, fault := l.ending(id)
		if fault == nil && lg == nil {
			continue // Its item was deleted.
		}
		if fault == nil {
			fault = lg.slot.strip(l.ctx)
		}
		if fault != nil && (lg == nil || lg.slot.whole()) {
			return &trouble{ErrCanReturn.Error(), errors.Join(ErrCanReturn, err, fault)}
		}
	}
	return nil
}

// firm makes the note last, if that is not sure. Before that no sign-in begins.
func (l *Link) firm() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.look(); err != nil || !l.loose {
		return err
	}
	if err := l.ports.Notes.Write(l.ctx, l.note); err != nil {
		return unwritten(err)
	}
	l.loose = false
	return nil
}

// connect gives a client for what is in a slot.
func (l *Link) connect(address string, kept *slot) (*cloud.Client, error) {
	return cloud.New(cloud.Options{Address: address, Credentials: kept, Base: l.ports.Base})
}

func (l *Link) login(address, id string) (*login, error) {
	kept := newSlot(l.ports.Vault, address, id)
	client, err := l.connect(address, kept)
	if err != nil {
		return nil, err
	}
	return &login{id: id, slot: kept, client: client}, nil
}

// adopt takes a sign-in among those of the note. The caller has l.mu.
func (l *Link) adopt(lg *login) {
	lg.ctx, lg.cancel = context.WithCancel(l.ctx)
	l.logins[lg.id] = lg
}

// reconnect gives a sign-in a new client, which knows only what the slot has.
func (l *Link) reconnect(lg *login) {
	again, err := l.connect(lg.client.Address(), lg.slot)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.logins[lg.id] == lg { // Others can have it, so it stays as it is.
		lg.cancel()
		l.adopt(&login{id: lg.id, slot: lg.slot, client: again})
	}
}

// open gives a sign-in of the note, and always the same one for an id: two clients would
// use up each other's tokens. The caller has l.mu.
func (l *Link) open(id string) (*login, error) {
	if lg := l.logins[id]; lg != nil {
		return lg, nil
	}
	lg, err := l.login(l.note.Address, id)
	if err != nil {
		return nil, err
	}
	l.adopt(lg)
	return lg, nil
}

// ending gives a sign-in that has to be ended, or nil when it has not: somebody else was
// faster, or by now it is the one that counts.
func (l *Link) ending(id string) (*login, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.look(); err != nil || !slices.Contains(l.note.Over, id) {
		return nil, err
	}
	return l.open(id)
}

// current gives the sign-in that counts, or nil when nobody is signed in. It asks neither
// the keychain nor the Cloud.
func (l *Link) current() (*login, Note, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.look(); err != nil || l.note.Login == "" {
		return nil, l.note, err
	}
	lg, err := l.open(l.note.Login)
	return lg, l.note, err
}

// signedIn is current after a look at the keychain. The item of a sign-out can be named as
// one that counts when somebody put an old note back. It only ends that session.
func (l *Link) signedIn(ctx context.Context) (*login, Note, error) {
	for {
		lg, note, err := l.current()
		if err != nil || lg == nil {
			return nil, note, err
		}
		session, who, err := lg.slot.read(ctx)
		if err != nil {
			return nil, note, err
		}
		if !reduced(session, who) {
			return lg, note, nil
		}
		if err := l.amend(l.ctx, func(n *Note) error {
			if n.Login == lg.id {
				delete(l.logins, lg.id) // Its client was told that nobody is there.
				part(n)
			}
			return nil
		}); err != nil {
			return nil, note, err
		}
		lg.cancel()
	}
}

// counts says whether a sign-in is still the one that counts.
func (l *Link) counts(lg *login) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.note.Login == lg.id
}

// Started is a sign-in that waits for the person.
type Started struct {
	Attempt string
	// Address is the Cloud's, in its one spelling.
	Address string
	// Open is the address for the person's browser.
	Open string
}

// Begin starts a sign-in, which takes the place of one that is under way. With a client
// id it is refused unless the Cloud names that client, and a secret that the provider
// demands comes from the caller alone. Without one the secret of the Cloud is used, and the
// caller is asked only when the Cloud gives none.
func (l *Link) Begin(ctx context.Context, address, clientID string) (Started, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	a, err := l.begin(ctx, address, clientID)
	if err != nil {
		return Started{}, err
	}
	open, err := a.shown(ctx)
	if err != nil {
		l.drop(a)
		return Started{}, err
	}
	return Started{Attempt: a.login.id, Address: a.login.client.Address(), Open: open}, nil
}

func (l *Link) begin(ctx context.Context, address, clientID string) (*attempt, error) {
	address, err := cloud.CanonicalAddress(address)
	if err != nil {
		return nil, err
	}
	asked := l.supersede()
	if err := l.free(ctx, address, nil); err != nil {
		return nil, err
	}
	lg, err := l.login(address, rand.Text())
	if err != nil {
		return nil, err
	}
	settings, challenge, clouds, err := howToSignIn(ctx, lg.client, clientID == "")
	if err != nil {
		return nil, said(err)
	}
	switch {
	case settings.GetIssuer() != l.ports.Issuer:
		return nil, fmt.Errorf("this Cloud signs people in at another provider than %s, so nobody is sent there", l.ports.Issuer)
	case !domainName.MatchString(settings.GetDomain()):
		return nil, errors.New("this Cloud does not say which organisation it is for, or not with a plain domain")
	case clientID != "" && clientID != settings.GetClientId():
		return nil, errors.New("the client file is of another client than the one that this Cloud names")
	case !canBeSecret(clouds):
		return nil, errors.New("this Cloud gives something that cannot be a client's secret; the Cloud's admin has to look at the client's file on the server")
	}
	return l.start(lg, Provider{Issuer: settings.GetIssuer(), ClientID: settings.GetClientId(), Domain: settings.GetDomain()}, challenge, clouds, asked)
}

// howToSignIn asks the Cloud, and for the client's secret only when it can be used.
func howToSignIn(ctx context.Context, client *cloud.Client, withSecret bool) (settings *cloudv1beta1.SignInSettings, challenge, secret string, err error) {
	if !withSecret {
		settings, challenge, err = client.BeginSignIn(ctx)
		return settings, challenge, "", err
	}
	settings, begun, err := client.BeginSignInWithSecret(ctx)
	return settings, begun.GetChallenge(), begun.GetClientSecret(), err
}

// free says why a sign-in at this address cannot go on, or nil. Only the same person can
// sign in over a sign-in, or beside a sign-out that is not finished, and only at the same
// Cloud. Before the person is known, who is nil.
func (l *Link) free(ctx context.Context, address string, who *account) error {
	note, err := l.read()
	if err != nil || note.Address == "" || who == nil && note.Address == address {
		return err
	}
	lg, note, err := l.signedIn(ctx)
	if err != nil {
		return err
	}
	return l.beside(ctx, address, who, lg, note)
}

// beside is free for a note, and for the sign-in that counts in it or nil.
func (l *Link) beside(ctx context.Context, address string, who *account, lg *login, note Note) error {
	if note.Address == "" || who == nil && note.Address == address {
		return nil // The note can be a later one than free began with.
	}
	if lg != nil {
		session, before, err := lg.slot.read(ctx)
		if err != nil {
			return err
		}
		if l.lives(session) {
			if note.Address != address {
				return fmt.Errorf("this computer is signed in to %s, and to one Cloud at a time; sign out there first with: herdsman cloud logout", note.Address)
			}
			if !before.same(*who) {
				return fmt.Errorf("somebody else is signed in to %s on this computer; sign them out first with: herdsman cloud logout", note.Address)
			}
		}
	}
	unfinished := fmt.Errorf("a sign-out at %s is not finished, and nobody else can sign in before that, or before the session has ended by itself; herdsman tries it again, and at once with: herdsman cloud logout", note.Address)
	full := who != nil && len(note.Over) >= mostOver
	for _, id := range note.Over {
		lg, err := l.ending(id)
		if err != nil {
			return err
		}
		if lg == nil {
			continue
		}
		session, before, err := lg.slot.read(ctx)
		if err != nil {
			return err
		}
		if l.lives(session) && (note.Address != address || !before.same(*who)) {
			return unfinished
		}
		if full && !l.lives(session) {
			_ = l.end(ctx, id) // This makes room, and asks no Cloud. The count below sees whether it did.
		}
	}
	if full {
		if note, err := l.read(); err != nil || len(note.Over) >= mostOver {
			return errors.Join(unfinished, err)
		}
	}
	return nil
}

// lives says whether the Cloud can still have this session.
func (l *Link) lives(session cloud.Session) bool {
	return session != (cloud.Session{}) && l.now().Before(session.Ends)
}

// Finished has one of the two.
type Finished struct {
	// NeedsSecret asks for the client's secret, for another call of Finish.
	NeedsSecret bool
	Who         Who
}

// Finish waits until the person has been at the provider, and signs them in at the Cloud.
// The sign-in counts from one moment on, when the note names it. Until then a caller that
// goes away, Cancel, Logout and another Begin stop it, and whoever was signed in still is.
// After that it stays, also when the caller does not hear of it.
func (l *Link) Finish(ctx context.Context, id, secret string) (Finished, error) {
	a := l.find(id)
	if a == nil {
		return Finished{}, ErrOvertaken
	}
	needsSecret, err := a.proven(ctx, secret)
	if err == nil && needsSecret {
		return Finished{NeedsSecret: true}, nil
	}
	var who Who
	if err == nil {
		who, err = l.join(ctx, a)
		// Now one of the two is over: this one, or the one that it took the place of. The
		// person does not wait for the end of that.
		l.Tick()
	}
	if err != nil {
		if l.drop(a); a.ctx.Err() != nil && ctx.Err() == nil && errors.Is(err, context.Canceled) && !errors.Is(err, ErrCanReturn) {
			err = ErrOvertaken
		}
		return Finished{}, err
	}
	return Finished{Who: who}, nil
}

// join signs the person in.
func (l *Link) join(ctx context.Context, a *attempt) (Who, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	defer context.AfterFunc(a.ctx, stop)()
	if err := l.turn.take(ctx); err != nil {
		return Who{}, err
	}
	defer l.turn.give()
	ctx, cancel := context.WithTimeout(ctx, 2*callLimit)
	defer cancel()
	lg, address := a.login, a.login.client.Address()
	who := account{provider: a.provider, subject: a.proof.Subject, email: a.proof.Email, grant: a.proof.Grant}
	if err := l.free(ctx, address, &who); err != nil {
		return Who{}, err
	}
	if err := l.move(ctx, address); err != nil {
		return Who{}, err
	}
	live := func() error {
		if l.attempt != a {
			return ErrOvertaken
		}
		return nil // For ctx the last look is in Notes.Write.
	}
	// It is announced before the Cloud makes a session, so none can be left that nobody
	// looks for.
	lg.slot.enroll(who)
	if err := l.amend(ctx, func(n *Note) error {
		if err := live(); err != nil {
			return err
		}
		if n.Address != "" && n.Address != address {
			return ErrOvertaken // The ids of a note are all of one Cloud.
		}
		if n.Computer == "" {
			n.Computer = rand.Text()
		}
		n.Address, n.Over = address, append(n.Over, lg.id)
		return nil
	}); err != nil {
		return Who{}, err
	}
	l.mu.Lock()
	l.adopt(lg)
	l.mu.Unlock()
	err := l.firm()
	var (
		note Note
		over []string
	)
	if err == nil {
		note, err = l.read()
	}
	if err == nil {
		_, err = lg.client.SignIn(ctx, a.challenge, a.proof.IDToken, note.Computer)
		err = said(err)
	}
	if err == nil {
		// This is where the sign-in counts, or does not.
		err = l.amend(ctx, func(n *Note) error {
			if err := live(); err != nil {
				return err
			}
			n.Over = slices.DeleteFunc(n.Over, func(id string) bool { return id == lg.id })
			if n.Login != "" {
				n.Over = append(n.Over, n.Login)
			}
			n.Login = lg.id
			over = slices.Clone(n.Over)
			return nil
		})
	}
	if err != nil {
		// Its client does not know a session that could not be kept, but the slot does.
		l.reconnect(lg)
		return Who{}, err
	}
	l.drop(a)
	session, _, _ := lg.slot.peek()
	if err := l.safe(over); err != nil {
		return Who{}, err
	}
	return known(lg, note, session, who), nil
}

// move takes leave of another Cloud, where nobody is signed in any more.
func (l *Link) move(ctx context.Context, address string) error {
	note, err := l.read()
	if err != nil || note.Address == "" || note.Address == address {
		return err
	}
	if err := l.amend(ctx, func(n *Note) error { part(n); return nil }); err != nil {
		return err
	}
	return l.settleBy(func(id string) error { return l.end(ctx, id) })
}

// part is the change of a sign-out.
func part(n *Note) {
	if n.Login != "" {
		n.Over, n.Login = append(n.Over, n.Login), ""
	}
}

// Cancel ends a sign-in that nobody finishes.
func (l *Link) Cancel(id string) {
	if a := l.find(id); a != nil {
		l.drop(a)
	}
}

// State says whether somebody is signed in.
type State int

// The states of a sign-in. Ended is for somebody who has to sign in again.
const (
	SignedOut State = iota
	SignedIn
	Ended
)

// Who is who is signed in, where, and until when.
type Who struct {
	State   State
	Address string
	Email   string // as the provider vouched for it
	// PersonID is the Cloud's id of the person. It stays when their email changes.
	PersonID string
	// Orders stands for the Cloud, the person and this computer together, because an
	// operation_id belongs to these. Another sign-in of the same person has the same, and
	// nobody can tell any of the three from it.
	Orders string
	// SignIn is the name for Ask. Another sign-in has another one.
	SignIn string
	Ends   time.Time
	// Doubt is why the Cloud could not be asked, or nil. The rest is then what is known
	// here.
	Doubt error
}

// known is what this computer knows about a sign-in that counts.
func known(lg *login, note Note, session cloud.Session, who account) Who {
	got := Who{State: SignedIn, Address: note.Address, Email: who.email, PersonID: session.PersonID, Ends: session.Ends, SignIn: nameOf(lg)}
	if session.PersonID != "" && note.Computer != "" {
		sum := sha256.Sum256([]byte("whose orders these are\n" + note.Address + "\n" + session.PersonID + "\n" + note.Computer))
		got.Orders = hex.EncodeToString(sum[:8])
	}
	return got
}

// WhoAmI asks the Cloud who is signed in. Without a sign-in it asks nobody.
func (l *Link) WhoAmI(ctx context.Context) (Who, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	for {
		lg, note, err := l.signedIn(ctx)
		if err != nil || note.Address == "" {
			return Who{}, err
		}
		if lg == nil {
			return Who{Address: note.Address, Doubt: errors.New("the sign-out is not finished; herdsman tries it again")}, nil
		}
		got, err := l.ask(ctx, lg, note)
		// An answer about a sign-in that does not count any more is none.
		if l.counts(lg) {
			return got, err
		}
	}
}

func (l *Link) ask(ctx context.Context, lg *login, note Note) (Who, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(lg.ctx, cancel)()
	asked := l.now()
	res, err := lg.client.WhoAmI(ctx)
	session, who, _ := lg.slot.peek()
	got := known(lg, note, session, who)
	switch {
	case err == nil:
		got.Ends = asked.Add(time.Duration(res.GetSessionEndsAtMs()-res.GetServerTimeMs()) * time.Millisecond)
		return got, nil
	case cloud.CodeOf(err) == cloud.NotSignedIn, !l.lives(session):
		got.State, got.Ends = Ended, time.Time{}
		return got, nil
	}
	got.Doubt = said(err)
	return got, nil
}

// Left is what a sign-out did.
type Left struct {
	// Address is the Cloud, or empty when nobody was signed in.
	Address string
	// Unfinished is what could not be done yet, or nil. Tick tries it again.
	Unfinished error
	// StillKept says that the keychain can still have the whole sign-in, and not only what
	// telling the Cloud needs.
	StillKept bool
}

// Logout forgets the person here and tells the Cloud. It is about whoever is signed in
// when it is called, and stops a sign-in that is under way. The provider is not told: it
// would end every sign-in of the person with this client, those for usage reports and those
// of other computers too. Its grant is deleted here.
func (l *Link) Logout(ctx context.Context) (Left, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	address := ""
	var over []string
	stop := func() {}
	// It is one step, so that no sign-in gets by: neither one that waits for the person, nor
	// one that only begins, nor a later one that this is not about.
	err := l.amend(l.ctx, func(n *Note) error {
		_, stop = l.detach()
		address = n.Address
		part(n)
		over = slices.Clone(n.Over)
		return nil
	})
	stop()
	if err != nil {
		l.supersede() // The note may not even have been read, and the sign-in under way stops all the same.
		return Left{}, err
	}
	if address == "" {
		return Left{}, nil
	}
	left := Left{Address: address, Unfinished: l.settle(ctx)}
	if err := l.safe(over); err != nil {
		return Left{}, err
	}
	if left.Unfinished == nil {
		return left, nil
	}
	left.Unfinished = said(left.Unfinished)
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range l.note.Over {
		lg := l.logins[id]
		left.StillKept = left.StillKept || slices.Contains(over, id) && (lg == nil || lg.slot.whole())
	}
	return left, nil
}

// settle ends the sign-ins that do not count any more. It has the turn for one at a time, so
// a sign-in can come in between.
func (l *Link) settle(ctx context.Context) error {
	return l.settleBy(func(id string) error {
		if err := l.turn.take(ctx); err != nil {
			return err
		}
		defer l.turn.give()
		return l.end(ctx, id)
	})
}

// settleBy goes through them, the last one first, and does each also when another fails.
func (l *Link) settleBy(end func(id string) error) error {
	// When this fails, the endings are what keeps the old sign-ins from coming back.
	_ = l.firm()
	note, err := l.read()
	if err != nil {
		return err
	}
	var failed []error
	for _, id := range slices.Backward(note.Over) {
		if err := end(id); err != nil {
			failed = append(failed, err)
			var keychain *keychainError
			if errors.As(err, &keychain) && errors.Is(keychain, context.DeadlineExceeded) {
				break // It would hang for the others too.
			}
		}
	}
	return errors.Join(failed...)
}

// end takes out of the keychain what a sign-out does not need, tells the Cloud that the
// sign-in is over, and deletes the item and then the id in the note. What is needed for telling stays in the keychain until that is done, or until
// the session has ended by itself. ctx is for telling the Cloud only, and a Cloud that does
// not answer holds nothing up here. The caller has the turn.
func (l *Link) end(ctx context.Context, id string) error {
	lg, err := l.ending(id)
	if err != nil || lg == nil {
		return err
	}
	lg.slot.leave()
	session, _, err := lg.slot.read(l.ctx)
	if err != nil {
		return err
	}
	if l.lives(session) {
		kept := lg.slot.bare(l.ctx)
		call, cancel := context.WithTimeout(ctx, tellLimit)
		told := said(lg.client.SignOut(call))
		cancel()
		if told != nil && l.lives(session) {
			// After a refusal its client tells the Cloud no more, and the next SignOut gives no
			// error. The Cloud can take it later, so that has to be a new client.
			l.reconnect(lg)
			return errors.Join(told, kept)
		}
	}
	if err := lg.slot.forget(l.ctx); err != nil {
		return err
	}
	return l.amend(l.ctx, func(n *Note) error {
		n.Over = slices.DeleteFunc(n.Over, func(over string) bool { return over == id })
		return nil
	})
}

// Tick is for the daemon's scheduler, and returns at once. It gets another day for a
// session before that ends, and finishes a sign-out. Without a sign-in it does nothing.
func (l *Link) Tick() {
	note, err := l.read()
	if err != nil {
		if l.ctx.Err() == nil {
			l.ports.Log("cloud: %v", err)
		}
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if note.Address == "" && !l.loose {
		return
	}
	// Somebody can have set the clock back, and then next is far away.
	early := l.next.Sub(l.now())
	if l.closed || l.working || early > 0 && early <= longestWait {
		return
	}
	l.working = true
	l.background.Go(func() {
		err := l.upkeep()
		l.mu.Lock()
		defer l.mu.Unlock()
		l.working = false
		if err == nil || l.ctx.Err() != nil {
			l.wait = 0
			return
		}
		l.wait = min(max(2*l.wait, firstWait), longestWait)
		l.next = l.now().Add(l.wait)
		l.ports.Log("cloud: %v", err)
	})
}

func (l *Link) upkeep() error {
	// The sign-in that counts comes first. The others can take longer.
	failed := l.prolong()
	ctx, cancel := context.WithTimeout(l.ctx, mostOver*tellLimit)
	defer cancel()
	return errors.Join(said(failed), said(l.settle(ctx)), l.firm())
}

// prolong gets another day for the session when it is time.
func (l *Link) prolong() error {
	if err := l.turn.take(l.ctx); err != nil {
		return err
	}
	defer l.turn.give()
	ctx, cancel := context.WithTimeout(l.ctx, callLimit)
	defer cancel()
	lg, _, err := l.signedIn(ctx)
	if err != nil || lg == nil {
		return err
	}
	// Whatever this asks for ends when the person signs out.
	defer context.AfterFunc(lg.ctx, cancel)()
	if err := l.ahead(ctx, lg); err != nil && lg.ctx.Err() == nil {
		return err
	}
	return nil
}

// ahead does what is to be done now for a session, so that it does not end too soon.
func (l *Link) ahead(ctx context.Context, lg *login) error {
	session, who, err := lg.slot.read(ctx)
	if err != nil {
		return err
	}
	if err := lg.slot.flush(ctx); err != nil {
		return err
	}
	now := l.now()
	switch {
	case session == (cloud.Session{}):
		return nil
	case !now.Before(session.Ends):
		// The clock here can be wrong, so the Cloud says it, and then nothing is kept.
		_, err = lg.client.WhoAmI(ctx)
	case now.Before(session.Ends.Add(-half)) || l.hopeless(lg):
		return nil
	default:
		err = l.extend(ctx, lg, who)
	}
	if session, _, _ := lg.slot.peek(); cloud.CodeOf(err) == cloud.NotSignedIn && session == (cloud.Session{}) {
		// That is an answer and no trouble. The keychain can still have failed.
		err = lg.slot.flush(ctx)
	}
	if err == nil {
		// Neither a wrong clock nor a Cloud with short sessions asks at every tick.
		l.mu.Lock()
		l.next = l.now().Add(longestWait)
		l.mu.Unlock()
	}
	return err
}

// extend gets a new proof for the person, and another day with it.
func (l *Link) extend(ctx context.Context, lg *login, who account) error {
	proof, err := l.ports.Prover.Renew(ctx, who.provider, who.grant)
	if err == nil && proof.Subject != who.subject {
		err = ErrProofEnded // It is about somebody else.
	}
	if errors.Is(err, ErrProofEnded) {
		l.mu.Lock()
		lg.final = true
		l.mu.Unlock()
		l.ports.Log("cloud: %v; the session goes on until its end", ErrProofEnded)
		return nil
	}
	if err != nil {
		return &trouble{err.Error(), err} // The words are those of our own adapter.
	}
	// The provider can have ended the grant of before.
	if err := lg.slot.regrant(ctx, proof); err != nil {
		return err
	}
	return lg.client.Extend(ctx, proof.IDToken)
}

func (l *Link) hopeless(lg *login) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return lg.final
}
