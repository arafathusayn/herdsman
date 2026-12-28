package cloudlink

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/sdk/cloud"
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
)

// Link is the sign-in of this computer at a Cloud. It is safe for several goroutines.
type Link struct {
	ports  Ports
	ctx    context.Context // ends with Close
	cancel context.CancelFunc
	// background has the sign-ins and the upkeep that are under way.
	background sync.WaitGroup
	// turn holds one value while something changes who is signed in.
	turn chan struct{}

	mu      sync.Mutex
	closed  bool
	noted   bool // note was read
	note    Note
	client  *cloud.Client // of note.Address, or nil until it is needed
	slot    *slot
	attempt *attempt
	working bool          // the upkeep runs
	next    time.Time     // no upkeep before it
	wait    time.Duration // after an upkeep that failed
	ended   bool          // the provider gives no new proof for the grant that is kept
	until   time.Time     // when a sign-out that the Cloud did not hear of is of no more use
}

// New prepares a Link. It reads and starts nothing.
func New(ports Ports) *Link {
	l := &Link{ports: ports, turn: make(chan struct{}, 1)}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	return l
}

// Close ends what is under way and waits for it. The sign-in stays.
func (l *Link) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.cancel()
	l.background.Wait()
}

// change waits for its turn to change who is signed in, and gives the note of then.
func (l *Link) change(ctx context.Context) (note Note, end func(), err error) {
	select {
	case l.turn <- struct{}{}:
	case <-ctx.Done():
		return Note{}, nil, ctx.Err()
	}
	end = func() { <-l.turn }
	if note, err = l.look(); err != nil {
		end()
		return Note{}, nil, err
	}
	return note, end, nil
}

// look gives the note. It is read once, because nobody else writes it.
func (l *Link) look() (Note, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return Note{}, ErrOvertaken
	}
	if !l.noted {
		note, err := l.ports.Notes.Read()
		if err != nil {
			return Note{}, fmt.Errorf("the note of the sign-in at a Cloud cannot be read: %w", err)
		}
		l.note, l.noted = note, true
	}
	return l.note, nil
}

func (l *Link) write(note Note) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if note == l.note {
		return nil
	}
	if err := l.ports.Notes.Write(note); err != nil {
		return fmt.Errorf("the note of the sign-in at a Cloud cannot be written: %w", err)
	}
	if note.Address != l.note.Address {
		l.client, l.slot = nil, nil
	}
	l.note = note
	return nil
}

// open gives the client of a Cloud, and always the same one for the Cloud of the note: two
// would use up each other's tokens.
func (l *Link) open(address string) (*cloud.Client, *slot, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.client != nil && l.note.Address == address {
		return l.client, l.slot, nil
	}
	kept := &slot{vault: l.ports.Vault, name: "cloud/" + address}
	client, err := cloud.New(cloud.Options{Address: address, Credentials: kept, Base: l.ports.Base})
	if err != nil {
		return nil, nil, err
	}
	if l.note.Address == address {
		l.client, l.slot = client, kept
	}
	return client, kept, nil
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
// id it is refused unless the Cloud names that client.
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
	return Started{Attempt: a.id, Address: a.client.Address(), Open: open}, nil
}

func (l *Link) begin(ctx context.Context, address, clientID string) (*attempt, error) {
	address, err := cloud.CanonicalAddress(address)
	if err != nil {
		return nil, err
	}
	note, end, err := l.change(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	if note.Address != "" && note.Address != address {
		_, kept, err := l.open(note.Address)
		if err != nil {
			return nil, err
		}
		if session, _, err := kept.read(ctx); err != nil {
			return nil, err
		} else if session != (cloud.Session{}) {
			return nil, fmt.Errorf("this computer is signed in to %s, and to one Cloud at a time; sign out there first", note.Address)
		}
	}
	client, kept, err := l.open(address)
	if err != nil {
		return nil, err
	}
	settings, challenge, err := client.BeginSignIn(ctx)
	if err != nil {
		return nil, err
	}
	switch {
	case settings.GetIssuer() != l.ports.Issuer:
		return nil, fmt.Errorf("this Cloud signs people in at another provider than %s, so nobody is sent there", l.ports.Issuer)
	case settings.GetDomain() == "":
		return nil, errors.New("this Cloud does not say which organisation it is for")
	case clientID != "" && clientID != settings.GetClientId():
		return nil, errors.New("the client file is of another client than the one that this Cloud names")
	}
	return l.start(client, kept, Provider{Issuer: settings.GetIssuer(), ClientID: settings.GetClientId(), Domain: settings.GetDomain()}, challenge)
}

// Finished has one of the three.
type Finished struct {
	// NeedsSecret asks for the client's secret, for another call of Finish.
	NeedsSecret bool
	// Replaces is the email of somebody else who is still signed in. The person has to
	// agree, and then Finish is called again.
	Replaces string
	Who      Who
}

// Finish waits until the person has been at the provider, and signs them in at the Cloud.
// Whoever was signed in before is so until that has worked. A caller that goes away ends
// the sign-in.
func (l *Link) Finish(ctx context.Context, id, secret string, replace bool) (Finished, error) {
	a := l.find(id)
	if a == nil {
		return Finished{}, ErrOvertaken
	}
	needsSecret, err := a.proven(ctx, secret)
	if err != nil {
		l.drop(a)
		return Finished{}, err
	}
	if needsSecret {
		return Finished{NeedsSecret: true}, nil
	}
	note, end, err := l.change(ctx)
	if err != nil {
		l.drop(a)
		return Finished{}, err
	}
	defer end()
	who := account{provider: a.provider, subject: a.proof.Subject, email: a.proof.Email, grant: a.proof.Grant}
	if note.Address == a.client.Address() {
		session, before, err := a.slot.read(ctx)
		if err != nil {
			l.drop(a)
			return Finished{}, err
		}
		if session != (cloud.Session{}) && !before.same(who) && !replace && l.find(id) != nil {
			return Finished{Replaces: before.email}, nil
		}
	}
	if !l.drop(a) {
		return Finished{}, ErrOvertaken
	}
	return l.join(ctx, note, a, who)
}

// join signs the person in. The note goes first, so that a crash leaves nothing in the
// keychain that nobody looks for.
func (l *Link) join(ctx context.Context, note Note, a *attempt, who account) (Finished, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	address := a.client.Address()
	if note.Leaving && note.Address == address {
		if err := a.client.SignOut(ctx); err != nil {
			return Finished{}, fmt.Errorf("an earlier sign-out is not finished: %w", err)
		}
	}
	next := Note{Computer: note.Computer, Address: address}
	if next.Computer == "" {
		next.Computer = rand.Text()
	}
	if err := l.write(next); err != nil {
		return Finished{}, err
	}
	l.mu.Lock()
	l.client, l.slot = a.client, a.slot
	l.mu.Unlock()
	person, err := a.client.SignIn(context.WithValue(ctx, joining{}, who), a.challenge, a.proof.IDToken, next.Computer)
	if err != nil {
		// Nobody was signed in there. A keychain that failed can have kept a part, and the
		// note goes back only when that is gone.
		if note.Address != address && a.slot.Save(context.WithoutCancel(ctx), cloud.Session{}) == nil {
			next.Address = note.Address
			err = errors.Join(err, l.write(next))
		}
		return Finished{}, err
	}
	l.mu.Lock()
	l.ended, l.next, l.wait = false, time.Time{}, 0
	l.mu.Unlock()
	session, _, _ := a.slot.peek()
	got := Who{State: SignedIn, Address: address, Email: person.GetEmail(), Ends: session.Ends}
	if got.Email == "" {
		got.Email = who.email
	}
	return Finished{Who: got}, nil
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
	Email   string
	Ends    time.Time
	// Doubt is why the Cloud could not be asked, or nil. The rest is then what is known
	// here.
	Doubt error
}

// WhoAmI asks the Cloud who is signed in. Without a sign-in it asks nobody.
func (l *Link) WhoAmI(ctx context.Context) (Who, error) {
	note, err := l.look()
	if err != nil || note.Address == "" {
		return Who{}, err
	}
	if note.Leaving {
		return Who{Address: note.Address, Doubt: errors.New("the sign-out is not finished; herdsman tries again")}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	client, kept, err := l.open(note.Address)
	if err != nil {
		return Who{}, err
	}
	res, err := client.WhoAmI(ctx)
	session, who, known := kept.peek()
	got := Who{State: SignedIn, Address: note.Address, Email: who.email, Ends: session.Ends}
	switch {
	case err == nil:
		if email := res.GetPerson().GetEmail(); email != "" {
			got.Email = email
		}
		return got, nil
	case cloud.CodeOf(err) == cloud.NotSignedIn, known && !l.ports.Now().Before(session.Ends):
		return Who{State: Ended, Address: note.Address, Email: who.email}, nil
	case !known:
		return Who{}, err // The keychain did not say anything.
	}
	got.Doubt = err
	return got, nil
}

// Left is what a sign-out did.
type Left struct {
	// Address is the Cloud, or empty when nobody was signed in.
	Address string
	// Unfinished is what could not be done yet, or nil. Tick tries it again.
	Unfinished error
	// StillKept says that the session is still in the keychain.
	StillKept bool
}

// Logout forgets the person here and tells the Cloud. The provider is not told: it would
// end every sign-in of the person with this client, those for usage reports and those of
// other computers too. Its grant is deleted here.
func (l *Link) Logout(ctx context.Context) (Left, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	l.drop(nil)
	note, end, err := l.change(ctx)
	if err != nil {
		return Left{}, err
	}
	defer end()
	l.drop(nil) // One that began while this waited.
	if note.Address == "" {
		return Left{}, nil
	}
	// A daemon that starts anew goes on with it.
	leaving := note
	leaving.Leaving = true
	if err := l.write(leaving); err != nil {
		return Left{}, err
	}
	left := Left{Address: note.Address}
	if left.Unfinished = l.leave(ctx, leaving); left.Unfinished != nil {
		_, kept, err := l.open(note.Address)
		if err != nil {
			return left, err
		}
		session, _, known := kept.peek()
		left.StillKept = !known || session != (cloud.Session{})
	}
	return left, nil
}

// leave finishes a sign-out.
func (l *Link) leave(ctx context.Context, note Note) error {
	client, kept, err := l.open(note.Address)
	if err != nil {
		return err
	}
	if session, _, err := kept.read(ctx); err == nil && session != (cloud.Session{}) {
		l.mu.Lock()
		l.until = session.Ends
		l.mu.Unlock()
	}
	if err := client.SignOut(ctx); err != nil {
		session, _, known := kept.peek()
		l.mu.Lock()
		over := !l.ports.Now().Before(l.until)
		l.mu.Unlock()
		// The session has ended at the Cloud by itself, so nobody has to be told any more.
		if !known || session != (cloud.Session{}) || !over {
			return err
		}
	}
	return l.write(Note{Computer: note.Computer})
}

// Tick is for the daemon's scheduler, and returns at once. It gets another day for a
// session before that ends, and finishes a sign-out. Without a sign-in it does nothing.
func (l *Link) Tick() {
	note, err := l.look()
	if err != nil {
		if l.ctx.Err() == nil {
			l.ports.Log("cloud: %v", err)
		}
		return
	}
	if note.Address == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.working || l.ports.Now().Before(l.next) {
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
		l.next = l.ports.Now().Add(l.wait)
		l.ports.Log("cloud: %v", err)
	})
}

func (l *Link) upkeep() error {
	ctx, cancel := context.WithTimeout(l.ctx, 2*callLimit)
	defer cancel()
	note, end, err := l.change(ctx)
	if err != nil {
		return err
	}
	defer end()
	if note.Address == "" {
		return nil
	}
	if note.Leaving {
		return l.leave(ctx, note)
	}
	client, kept, err := l.open(note.Address)
	if err != nil {
		return err
	}
	session, who, err := kept.read(ctx)
	if err != nil {
		return err
	}
	now := l.ports.Now()
	switch {
	case session == (cloud.Session{}):
		return nil
	case !now.Before(session.Ends):
		// The clock here can be wrong, so the Cloud says it, and then nothing is kept.
		_, err := client.WhoAmI(ctx)
		return unlessEnded(err)
	case now.Before(session.Ends.Add(-half)) || l.hopeless():
		return nil
	}
	return l.extend(ctx, client, kept, who)
}

// extend gets a new proof for the person, and another day with it.
func (l *Link) extend(ctx context.Context, client *cloud.Client, kept *slot, who account) error {
	proof, err := l.ports.Prover.Renew(ctx, who.provider, who.grant)
	if err == nil && proof.Subject != who.subject {
		err = ErrProofEnded // It is about somebody else.
	}
	if errors.Is(err, ErrProofEnded) {
		l.mu.Lock()
		l.ended = true
		l.mu.Unlock()
		l.ports.Log("cloud: %v; the session goes on until its end", err)
		return nil
	}
	if err != nil {
		return err
	}
	if proof.Grant != who.grant {
		// The provider can have ended the one of before.
		if err := kept.regrant(ctx, proof.Grant); err != nil {
			return err
		}
	}
	if err := unlessEnded(client.Extend(ctx, proof.IDToken)); err != nil {
		return err
	}
	// A Cloud with shorter sessions is not asked at every tick.
	l.mu.Lock()
	l.next = l.ports.Now().Add(longestWait)
	l.mu.Unlock()
	return nil
}

func (l *Link) hopeless() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ended
}

// unlessEnded takes the end of a session for an answer and no trouble.
func unlessEnded(err error) error {
	if cloud.CodeOf(err) == cloud.NotSignedIn {
		return nil
	}
	return err
}
