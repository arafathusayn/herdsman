package rpc_test

import (
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// A computer that did not hear the answer signs out again, for as long as a day. It may
// have only a token that a renewal or another day used up, because that answer was lost.
func TestASignOutCanComeAgain(t *testing.T) {
	for name, next := range map[string]func(*site) (*cloudv1beta1.Tokens, error){
		"with the last token": nil,
		"after a lost renewal": func(s *site) (*cloudv1beta1.Tokens, error) {
			res, err := s.sessions("nobody").Renew(t.Context(), &cloudv1beta1.RenewRequest{RenewalToken: s.tokens["bob"].Renewal})
			return res.GetTokens(), err
		},
		"after a lost other day": func(s *site) (*cloudv1beta1.Tokens, error) {
			res, err := s.sessions("nobody").Extend(t.Context(), &cloudv1beta1.ExtendRequest{RenewalToken: s.tokens["bob"].Renewal, IdToken: s.Google.Token(s.Proof("bob", ""))})
			return res.GetTokens(), err
		},
	} {
		s := newSite(t)
		s.enter("bob")
		s.Clock.Add(time.Minute)
		access := s.tokens["bob"].Access
		if next != nil {
			got, err := next(s)
			noError(t, err)
			access = got.GetAccessToken()
		}
		if _, err := s.Authenticate(t.Context(), access); err != nil {
			t.Fatalf("%s: they are not in before: %v", name, err)
		}
		for _, wait := range []time.Duration{0, 15 * time.Minute, 12 * time.Hour, 36 * time.Hour} {
			s.Clock.Add(wait)
			if _, err := s.sessions("nobody").SignOut(t.Context(), &cloudv1beta1.SignOutRequest{RenewalToken: s.tokens["bob"].Renewal}); err != nil {
				t.Errorf("%s, %v later: %v", name, wait, err)
			}
			if _, err := s.Authenticate(t.Context(), access); err == nil {
				t.Errorf("%s, %v later: they are still in", name, wait)
			}
		}
	}
}

// Whoever signs in again on the same computer has two sessions until the old one is ended.
// Each of them can be ended without the other.
func TestTwoSessionsOnOneComputer(t *testing.T) {
	for _, ends := range []int{0, 1} {
		s := newSite(t)
		var both [2]*cloudv1beta1.Tokens
		for i := range both {
			s.Clock.Add(time.Minute)
			challenge := s.Challenge()
			in, err := s.sessions("nobody").Exchange(t.Context(), &cloudv1beta1.ExchangeRequest{Challenge: challenge, IdToken: s.Google.Token(s.Proof("bob", s.Home.Nonce(challenge))), ComputerId: peopletest.Computer})
			noError(t, err)
			both[i] = in.GetTokens()
		}
		for _, tokens := range both {
			if _, err := s.Authenticate(t.Context(), tokens.GetAccessToken()); err != nil {
				t.Errorf("beside the other one: %v", err)
			}
		}
		_, err := s.sessions("nobody").SignOut(t.Context(), &cloudv1beta1.SignOutRequest{RenewalToken: both[ends].GetRenewalToken()})
		noError(t, err)
		if _, err := s.sessions("nobody").Renew(t.Context(), &cloudv1beta1.RenewRequest{RenewalToken: both[1-ends].GetRenewalToken()}); err != nil {
			t.Errorf("the other one ended too: %v", err)
		}
		_, err = s.sessions("nobody").Renew(t.Context(), &cloudv1beta1.RenewRequest{RenewalToken: both[ends].GetRenewalToken()})
		wantCode(t, "the one that ended", err, cloud.NotSignedIn)
	}
}
