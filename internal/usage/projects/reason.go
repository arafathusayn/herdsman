package projects

// Reason says why work is in no project.
type Reason string

const (
	// These are about a session.
	NotConfirmed   Reason = "the start of the session is not confirmed"
	NotCertain     Reason = "its repository was not certain at the start"
	RemotesChanged Reason = "its remotes changed"
	NotChecked     Reason = "its remotes were not looked at again yet"
	SetBack        Reason = "the clock was set back while it ran"
	Resting        Reason = "usage is not reported now"
	NoLook         Reason = "it waits for a look at the Cloud"
	NoYes          Reason = "there is no yes for its project"
	NoProject      Reason = "its repository is in no project of yours"
	NotCovered     Reason = "the yes for its project does not cover the repository"
	TwoProjects    Reason = "its repository is in two projects that are on"
	OtherRemote    Reason = "another remote is of another project"

	// These are about one number.
	NoAccount         Reason = "the tool did not say which account it used"
	OtherOrganisation Reason = "the account is or was one of another organisation"
	OwnWithoutYes     Reason = "there is no yes for own use of the service"
	Unclear           Reason = "nobody can tell what is new in the number"
	WentBack          Reason = "a running total went back"
	NoTime            Reason = "the tool gave no safe time"
	BeforeSession     Reason = "the work can be from before the session"
	BeforeRun         Reason = "the work can be from before the run"
	AfterArrival      Reason = "the time of the work is after its arrival"
	Midnight          Reason = "the work can be of two days"
	TooLarge          Reason = "the sum is too large"
	TooManyAccounts   Reason = "the session has too many accounts"
)

// excluded says whether the work is not meant to be counted at all. Then nothing is
// missing. To say so in a record would tell others about another account, or about a no.
func (r Reason) excluded() bool { return r == OtherOrganisation || r == OwnWithoutYes }

// until gives the last day on which a series that begins later has the gap too. Lost work
// can be of any time in the run, or of the days until it arrived. It is empty when only the
// series that are there already have the gap.
func (r Reason) until(arrived string) string {
	switch r {
	case NotChecked, NoAccount, Unclear, WentBack, NoTime:
		return "9999-12-31"
	case Midnight:
		return arrived
	}
	return ""
}
