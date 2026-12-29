package rpc

import (
	"context"
	"errors"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// sessions has the calls of a sign-in.
func sessions(o Options) []guard.Route {
	const service = cloudv1beta1.SessionServiceName
	return []guard.Route{
		serve(o, cloudv1beta1.DiscoveryServiceName, "Describe", func(context.Context, people.Subject, *cloudv1beta1.DescribeRequest) (*cloudv1beta1.DescribeResponse, error) {
			a := o.About
			return &cloudv1beta1.DescribeResponse{
				InstallationId: a.Installation, Address: a.Address, Version: a.Version,
				SignIn: &cloudv1beta1.SignInSettings{Issuer: a.Issuer, ClientId: a.ClientID, Domain: a.Domain},
			}, nil
		}),
		serve(o, service, "BeginSignIn", func(_ context.Context, _ people.Subject, req *cloudv1beta1.BeginSignInRequest) (*cloudv1beta1.BeginSignInResponse, error) {
			challenge, err := o.SignIns.Challenge()
			return &cloudv1beta1.BeginSignInResponse{Challenge: challenge, ClientSecret: o.ClientSecret(req.GetDesktopClientId())}, err
		}),
		serve(o, service, "Exchange", o.exchange),
		serve(o, service, "Renew", func(ctx context.Context, _ people.Subject, req *cloudv1beta1.RenewRequest) (*cloudv1beta1.RenewResponse, error) {
			tokens, err := o.SignIns.Renew(ctx, req.GetRenewalToken())
			if err == nil {
				o.made(ctx, tokens)
			}
			return &cloudv1beta1.RenewResponse{Tokens: tokensOf(tokens)}, err
		}),
		serve(o, service, "Extend", func(ctx context.Context, _ people.Subject, req *cloudv1beta1.ExtendRequest) (*cloudv1beta1.ExtendResponse, error) {
			tokens, err := o.SignIns.Extend(ctx, req.GetRenewalToken(), req.GetIdToken())
			if err == nil {
				o.made(ctx, tokens)
			}
			return &cloudv1beta1.ExtendResponse{Tokens: tokensOf(tokens)}, err
		}),
		serve(o, service, "SignOut", func(ctx context.Context, _ people.Subject, req *cloudv1beta1.SignOutRequest) (*cloudv1beta1.SignOutResponse, error) {
			return &cloudv1beta1.SignOutResponse{}, o.SignIns.SignOut(ctx, req.GetRenewalToken())
		}),
		serve(o, service, "WhoAmI", func(ctx context.Context, who people.Subject, _ *cloudv1beta1.WhoAmIRequest) (*cloudv1beta1.WhoAmIResponse, error) {
			me, err := o.People.WhoAmI(ctx, who)
			return &cloudv1beta1.WhoAmIResponse{Person: personOf(me.Person, &me.PlatformAdmin), SessionEndsAtMs: me.Ends.UnixMilli(), ServerTimeMs: me.Now.UnixMilli()}, err
		}),
	}
}

// errUnfinished reports a sign-in whose proof is used up and that has no answer.
var errUnfinished = errors.New("the sign-in has to begin again")

// made has the session ended when nobody hears of its tokens. After a renewal too: the
// token of before is used up, and whoever comes with it again is taken for a thief.
func (o Options) made(ctx context.Context, tokens people.Tokens) {
	guard.Made(ctx, func(ctx context.Context) {
		if err := o.SignIns.SignOut(ctx, tokens.Renewal); err != nil {
			o.Trouble(err)
		}
	})
}

// exchange also says who signed in, which is asked like any other question of that person.
// When there is no answer to it, the challenge is used up all the same. So no failure may
// say that the same request can work later.
func (o Options) exchange(ctx context.Context, _ people.Subject, req *cloudv1beta1.ExchangeRequest) (*cloudv1beta1.ExchangeResponse, error) {
	tokens, err := o.SignIns.Exchange(ctx, req.GetChallenge(), req.GetIdToken(), req.GetComputerId())
	if err != nil {
		return nil, err
	}
	o.made(ctx, tokens)
	person, err := o.personWith(ctx, tokens.Access)
	if err != nil {
		o.Trouble(err)
		return nil, errUnfinished
	}
	return &cloudv1beta1.ExchangeResponse{Tokens: tokensOf(tokens), Person: person}, nil
}

func (o Options) personWith(ctx context.Context, access string) (*cloudv1beta1.Person, error) {
	who, err := o.SignIns.Authenticate(ctx, access)
	if err != nil {
		return nil, err
	}
	if err := guard.AnswerFor(ctx, who); err != nil {
		return nil, err
	}
	me, err := o.People.WhoAmI(ctx, who)
	return personOf(me.Person, &me.PlatformAdmin), err
}

func tokensOf(t people.Tokens) *cloudv1beta1.Tokens {
	return &cloudv1beta1.Tokens{
		AccessToken: t.Access, AccessEndsAtMs: t.AccessExpires.UnixMilli(),
		RenewalToken: t.Renewal, SessionEndsAtMs: t.Mark.UnixMilli(),
		ServerTimeMs: t.Given.UnixMilli(),
	}
}
