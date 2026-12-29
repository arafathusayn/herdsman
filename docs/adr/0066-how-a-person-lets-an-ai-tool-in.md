# 0066: How a person lets an AI tool in

Status: accepted

## Context

An AI tool gets a sign-in of its own when a person says yes ([ADR 0063](0063-an-ai-tool-has-a-sign-in-of-its-own.md)), and an admin has registered the tool before ([ADR 0065](0065-an-admin-registers-the-ai-tools.md)). This record is about what lies between: the page that asks the person, and the addresses that a tool talks to. The person often comes without a session. A browser follows links from everywhere, so the request can also come from somebody who wants to be let in by mistake.

## Decision

**The Cloud is its own authorization server.** It speaks the parts of OAuth 2.1 that MCP needs: a code with PKCE, tokens for that code, and their renewal. Two documents say where, at `/.well-known/oauth-protected-resource/mcp` ([RFC 9728](https://www.rfc-editor.org/rfc/rfc9728)) and `/.well-known/oauth-authorization-server` ([RFC 8414](https://www.rfc-editor.org/rfc/rfc8414)). Every address in them, and the `iss` in each answer ([RFC 9207](https://www.rfc-editor.org/rfc/rfc9207)), is the public address from the settings. No header of a request changes it.

**Until the tool and its address are right, nobody is sent anywhere.** The person sees a page. Afterwards the tool hears what is wrong with the rest of its request.

**The request waits in the browser.** It is in a cookie for up to 10 minutes, with a code of the running process, so nobody can change it, and a stranger fills nothing on the server. A `state` longer than 1000 bytes is refused, because it would not fit.

**Only the sign-in that began from a request leads to its question.** The page of the request has a mark in its form, and the attempt to sign in is written into the cookie. When both match, the person comes to the question. Every other sign-in takes the request away. It ends at the start page, or, when it began from the page of a tool, at one that says to start again there. Otherwise another site could plant a request, and the person would meet its question after a sign-in that they began for another reason.

**A page asks, each time.** It names the tool, the account, and where the answer goes. It says what the tool can read with the person's rights of today, with the number of people and projects, and that this grows with those rights. For a program on the same computer it says that nobody can tell which program it is.

It names what the tool gets: ids, email addresses and names of projects, and no roles or usage.

**An answer counts once,** for the request and the person that the page showed. A form carries a mark of both. When another request came since, or somebody else signed in, nothing is done.

**The guard passes on one cookie.** The route of the question needs a session like every page, and the request. The guard checks the session and hides it, and gives the handler the other cookie alone.

**The rule for forms names one more origin.** Browsers apply `form-action` to the redirect that answers a form too. So the page of the question allows this Cloud and the origin of the one address that was checked. No other page does.

**The answer is only in the address of a `303`.** There is no text with it, nothing is kept, and the next page does not hear where the browser was.

**The rules about codes and tokens decide first.** At the address for tokens a used code ends the sign-in of its tool, whatever else is wrong with the request. Only after they refused it, the answer says what was missing. A tool that does not hear of its tokens has none: the sign-in ends, also when the connection breaks under the answer.

**A tool can leave its address out when it brings the code.** [OAuth 2.1](https://datatracker.ietf.org/doc/html/draft-ietf-oauth-v2-1-13#section-10.2) does, and OAuth 2.0 repeats it. An address that is there has to be the one of the request. The code stays bound to the client, the resource and the challenge either way.

**Each caller has a limit** at the two addresses that need no sign-in, before any other work. A caller is an address, or a whole network of IPv6. With `--behind-proxy` it is the last address in `X-Forwarded-For`. This header counts for nothing else.

**The operator can name another header** with `--caller-header`, because some proxies put the changing address of one of their own machines last. It has to be there once and hold one address. Otherwise the request counts for one caller that all such requests share. Neither `X-Forwarded-For` nor the connection is asked then: they could give that caller many names, and nobody would notice the mistake. The log says that it happens, without the address or the value.

**A person has a list of their own tools** at `/ai-tools` and can end each one. To sign out in the browser does not end them. The page after it says so, and links to the list. A tool that has not come with its code yet is in the list too, with the time that it has left for that, and can be ended.

## What lost

- **The request in the address of the sign-in.** Then the server would send browsers to where an address says.
- **The request in the store.** Anybody could fill it without an account.
- **To remember a yes.** The next request of a program that uses the same registration would get a code without anybody noticing.
- **A list of scopes.** There is one thing to allow. A `scope` in a request is not looked at.
- **A number of proxies to count back in `X-Forwarded-For`.** It is wrong as soon as a proxy adds one address more or less, and then callers may choose who they are.
- **One more limit for all callers together.** One caller could then hold up everybody. The guide says how to test the limit at one's own proxy instead.
- **An address where a tool ends its own sign-in ([RFC 7009](https://www.rfc-editor.org/rfc/rfc7009)).** It can come later. Until then a person ends it, or the day does.

## Consequences

A restart of the server ends the questions that wait. The person starts again in the tool.

With two requests in two tabs, the one that came last can be answered. When the person signs in from the page of the older one, both are over, and a page says to start again in the tool.

A proxy that passes on `X-Forwarded-For` as it came lets a caller choose who they are for the limit. It has to add the address itself. When it adds none, all callers that come over the same machine of the proxy share one limit. When the last address is one that changes, nobody is held back, and the server cannot see that. A proxy that passes on the header of `--caller-header` as it came lets a caller choose too.

An `https` address that is a number instead of a name can be registered. The rules for the content policy know only 127.0.0.1 as a number, so a browser that follows them to the letter does not go to such an address from the question.
