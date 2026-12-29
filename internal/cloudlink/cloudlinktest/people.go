package cloudlinktest

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
	"google.golang.org/protobuf/proto"
)

// People is a Cloud with people in it and what an admin does about them. Whoever signs in
// is an admin here: the rights are the real Cloud's to test. After an order without an
// answer the server can still be at work, so then a test uses the fields within Still.
type People struct {
	*Cloud
	// Everybody is the list. The fields here are for the test to set between the calls.
	Everybody []*cloudv1beta1.Person
	// PageSize is the most that a page has, or 0 for what was asked.
	PageSize int
	// Changing is how many times the second page says that the list has changed.
	Changing int
	// Lost is how many orders are done without an answer.
	Lost int
	// Page gives the page of a proxy with a 404 in the place of each lost answer.
	Page bool
	// Refusal is the answer to every order, or nil. It is asked for after what was lost.
	Refusal error
	// Safe is what a change says about itself.
	Safe bool

	// Bare answers each order with nothing, and does not do it.
	Bare bool

	by     string // whose call is served
	orders map[string]string
	// Done are the orders that did something, as "EndAccess person-x", and Heard all that came.
	Done, Heard []string
}

// Still does something while no call is served.
func (p *People) Still(do func()) { p.mu.Lock(); defer p.mu.Unlock(); do() }

// ServeHTTP implements http.Handler.
func (p *People) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !strings.Contains(req.URL.Path, cloudv1beta1.PeopleServiceName) {
		p.Cloud.ServeHTTP(w, req)
		return
	}
	p.signedIn(w, req, cloudv1beta1.NewPeopleServiceHandler(p))
}

// signedIn answers only who is signed in, and one call at a time.
func (p *People) signedIn(w http.ResponseWriter, req *http.Request, handler http.Handler) {
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	p.mu.Lock()
	defer p.mu.Unlock()
	in := slices.IndexFunc(p.sessions, func(s *session) bool { return s.access == token && !s.over && p.Now().Before(s.accessEnds) })
	if in < 0 {
		rpc.WriteError(w, cloud.Failure(cloud.NotSignedIn, "sign in again", nil))
		return
	}
	p.by = p.sessions[in].subject + " at " + p.sessions[in].computer
	if p.Bare {
		body, _ := io.ReadAll(req.Body)
		if strings.Contains(string(body), "op_") {
			w.Header().Set("Content-Type", rpc.ContentTypeProto)
			return // 200 with nothing in it, as from a proxy.
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	defer func() {
		switch lost := recover(); lost {
		case nil:
		case proxyPage{}:
			http.Error(w, "<html>not found</html>", http.StatusNotFound)
		default:
			panic(lost)
		}
	}()
	handler.ServeHTTP(w, req)
}

type proxyPage struct{}

// ListPeople implements PeopleService.
func (p *People) ListPeople(_ context.Context, req *cloudv1beta1.ListPeopleRequest) (*cloudv1beta1.ListPeopleResponse, error) {
	rows, next, err := page(p, p.Everybody, req.GetPageSize(), req.GetPageToken())
	return &cloudv1beta1.ListPeopleResponse{People: rows, NextPageToken: next}, err
}

// page cuts one page out of a list.
func page[T proto.Message](p *People, all []T, asked int32, token string) (rows []T, next string, err error) {
	from, _ := strconv.Atoi(token)
	if from > 0 && p.Changing > 0 {
		p.Changing--
		return nil, "", cloud.Failure(cloud.ListChanged, "start again", nil)
	}
	size := int(asked)
	if p.PageSize > 0 {
		size = min(size, p.PageSize)
	}
	to := min(from+size, len(all))
	for _, row := range all[from:to] {
		rows = append(rows, proto.CloneOf(row))
	}
	if to < len(all) {
		next = strconv.Itoa(to)
	}
	return rows, next, nil
}

func (p *People) order(what, operation, person string, do func(*cloudv1beta1.Person)) (*cloudv1beta1.Change, error) {
	return p.once(what+" "+person, operation, func() error {
		i := slices.IndexFunc(p.Everybody, func(q *cloudv1beta1.Person) bool { return q.GetId() == person })
		if i < 0 {
			return cloud.Failure(cloud.Denied, "", nil)
		}
		do(p.Everybody[i])
		return nil
	})
}

// once does an order the first time that its id comes.
func (p *People) once(order, operation string, do func() error) (*cloudv1beta1.Change, error) {
	p.Heard = append(p.Heard, operation)
	if p.Lost == 0 && p.Refusal != nil {
		return nil, p.Refusal
	}
	key := p.by + " " + operation // An operation belongs to a person on a computer.
	if before, known := p.orders[key]; known && before != order {
		return nil, cloud.Failure(cloud.OperationReused, "used", nil)
	} else if !known {
		if err := do(); err != nil {
			return nil, err
		}
		if p.orders == nil {
			p.orders = map[string]string{}
		}
		p.orders[key] = order
		p.Done = append(p.Done, order)
	}
	if p.Lost > 0 {
		p.Lost--
		if p.Page {
			panic(proxyPage{})
		}
		panic(http.ErrAbortHandler) // The connection breaks off.
	}
	return &cloudv1beta1.Change{Safe: p.Safe}, nil
}

func (p *People) end(person *cloudv1beta1.Person) {
	for _, s := range p.sessions {
		if PersonID(s.subject) == person.GetId() {
			s.over = true
		}
	}
}

// EndAccess implements PeopleService.
func (p *People) EndAccess(_ context.Context, req *cloudv1beta1.EndAccessRequest) (*cloudv1beta1.EndAccessResponse, error) {
	change, err := p.order("EndAccess", req.GetOperationId(), req.GetPersonId(), p.end)
	return &cloudv1beta1.EndAccessResponse{Change: change}, err
}

// RemovePerson implements PeopleService.
func (p *People) RemovePerson(_ context.Context, req *cloudv1beta1.RemovePersonRequest) (*cloudv1beta1.RemovePersonResponse, error) {
	change, err := p.order("RemovePerson", req.GetOperationId(), req.GetPersonId(), func(q *cloudv1beta1.Person) {
		p.end(q)
		q.State = cloudv1beta1.PersonState_PERSON_STATE_REMOVED
	})
	return &cloudv1beta1.RemovePersonResponse{Change: change}, err
}

// TakeBackPerson implements PeopleService.
func (p *People) TakeBackPerson(_ context.Context, req *cloudv1beta1.TakeBackPersonRequest) (*cloudv1beta1.TakeBackPersonResponse, error) {
	change, err := p.order("TakeBackPerson", req.GetOperationId(), req.GetPersonId(), func(q *cloudv1beta1.Person) {
		q.State = cloudv1beta1.PersonState_PERSON_STATE_ACTIVE
	})
	return &cloudv1beta1.TakeBackPersonResponse{Change: change}, err
}

// PurgePerson implements PeopleService.
func (p *People) PurgePerson(_ context.Context, req *cloudv1beta1.PurgePersonRequest) (*cloudv1beta1.PurgePersonResponse, error) {
	change, err := p.order("PurgePerson", req.GetOperationId(), req.GetPersonId(), func(q *cloudv1beta1.Person) { q.Email = "" })
	return &cloudv1beta1.PurgePersonResponse{Change: change}, err
}

// GrantPlatformAdmin implements PeopleService.
func (p *People) GrantPlatformAdmin(_ context.Context, req *cloudv1beta1.GrantPlatformAdminRequest) (*cloudv1beta1.GrantPlatformAdminResponse, error) {
	change, err := p.order("GrantPlatformAdmin", req.GetOperationId(), req.GetPersonId(), func(q *cloudv1beta1.Person) { q.PlatformAdmin = new(true) })
	return &cloudv1beta1.GrantPlatformAdminResponse{Change: change}, err
}

// RevokePlatformAdmin implements PeopleService.
func (p *People) RevokePlatformAdmin(_ context.Context, req *cloudv1beta1.RevokePlatformAdminRequest) (*cloudv1beta1.RevokePlatformAdminResponse, error) {
	change, err := p.order("RevokePlatformAdmin", req.GetOperationId(), req.GetPersonId(), func(q *cloudv1beta1.Person) { q.PlatformAdmin = new(false) })
	return &cloudv1beta1.RevokePlatformAdminResponse{Change: change}, err
}
