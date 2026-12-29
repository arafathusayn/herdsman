package cloudlink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"

	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// keychainError is a trouble of the keychain. Its words are those of our own adapter.
type keychainError struct{ cause error }

func (e *keychainError) Error() string {
	if errors.Is(e.cause, context.DeadlineExceeded) {
		return "the keychain did not answer in time"
	}
	return "the keychain: " + e.cause.Error()
}

func (e *keychainError) Unwrap() error { return e.cause }

// trouble is a failed call in our own words.
type trouble struct {
	text  string
	cause error
}

func (t *trouble) Error() string { return t.text }
func (t *trouble) Unwrap() error { return t.cause }

// sentences are for the codes of a Cloud.
var sentences = map[cloud.Code]string{
	cloud.Denied:       "the Cloud does not allow it",
	cloud.NotSignedIn:  "the Cloud wants the person to sign in again",
	cloud.ProofRefused: "the Cloud did not take the provider's proof; it may not know this person, or one of the clocks is wrong",
	cloud.Invalid:      "the Cloud did not understand the request; the two may be of versions that do not fit",
	cloud.TooMany:      "the Cloud is asked too often at the moment",
	cloud.Full:         "the Cloud has no room at the moment",
	cloud.Closed:       "the Cloud was restored and is not open yet",
	cloud.Unavailable:  "the Cloud does not work at the moment",
}

// said puts our own words in the place of those of a Cloud, or of whoever answered instead.
// Theirs go into no log and no answer. errors.Is, errors.As and cloud.CodeOf still find the
// cause.
func said(err error) error {
	if err == nil {
		return nil
	}
	var (
		keychain *keychainError
		already  *trouble
		name     *net.DNSError
		network  *net.OpError
		record   tls.RecordHeaderError
		cert     *tls.CertificateVerificationError
		unknown  x509.UnknownAuthorityError
	)
	text := "the Cloud could not be asked, or something else answered in its place"
	code := cloud.CodeOf(err)
	switch {
	case errors.As(err, &already):
		return err
	case errors.As(err, &keychain):
		text = keychain.Error()
	case errors.Is(err, context.Canceled):
		text = "it was stopped"
	case errors.Is(err, context.DeadlineExceeded):
		text = "the Cloud or the keychain did not answer in time"
	case errors.Is(err, cloud.ErrOtherAddress):
		text = cloud.ErrOtherAddress.Error()
	case sentences[code] != "":
		text = sentences[code]
	case code != "":
		text = "the Cloud refused the call"
	case errors.As(err, &name):
		text = "the Cloud's name is not known here; is this computer online?"
	case errors.As(err, &cert), errors.As(err, &unknown), errors.As(err, &record):
		text = "there is no safe connection to the Cloud: its certificate is not good"
	case errors.As(err, &network):
		text = "there is no connection to the Cloud"
	}
	return &trouble{text, err}
}
