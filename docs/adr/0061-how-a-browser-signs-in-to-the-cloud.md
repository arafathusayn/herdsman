# 0061: How a browser signs in to the Cloud

Status: accepted

## Context

People sign in to a Cloud with a terminal ([ADR 0049](0049-how-people-sign-in-to-the-cloud.md)). A browser is another place. It sends its cookies with every request to a host, also with one that a page of somebody else asks for. It shows an address to whoever looks, keeps pages for the back button, and is sometimes shared. A person who signs in with it must get no more than the table of rights gives to a browser ([ADR 0046](0046-the-cloud-s-rights-are-one-table.md)).

## Decision

**It is off.** `herdsman cloud serve --web-client-file <path>` turns it on. Without that, the server has none of these routes.

**Google has a client of its own for browsers.** Its secret stands in the JSON file that Google's console gives. The server gets the path of the file, never the secret. The file has to be private and lie outside the folder of the installation, and it is read at each start. The secret is in no setting, argument, log or database. The server does not start when the file belongs to the client for terminals, or does not name the one address that Google sends a browser back to: the public address with `/sign-in/callback` behind it. A token for one client does not count for the other.

**The secret of an attempt ties the sign-in to the browser that began it.** It is a random text with its own time and a code of the running process, in a cookie, and lasts 5 minutes. The `state`, the `nonce` and the verifier of PKCE are derived from it, each with a hash, so none of them leads to another or back. What comes back counts only with that cookie. So nobody can finish a sign-in that somebody else began, and nobody can be signed in as somebody else without noticing. The attempt is used up in the transaction that makes the session. A challenge for a terminal has another key, and neither counts as the other. With two tabs, the one that began last can finish.

**The issuer has to be in the answer, and it is looked at before the code goes anywhere.** Google's [description of itself](https://accounts.google.com/.well-known/openid-configuration) says `authorization_response_iss_parameter_supported: true`, so an answer without `iss` is refused. The two addresses at Google are fixed in the program, and a redirect is not followed. A token in the address of the callback is not looked at, and a name that is there twice is refused.

**A session is a random text in a cookie.** The store has its SHA-256. It lasts 8 hours, and never longer than the mark of 24 hours after Google vouched for the person. Nothing renews it: whoever wants to go on signs in at Google again. It is a sign-in like that of a terminal, with one token of a kind of its own, and its end is the mark of the sign-in. So a sign-out, the end of somebody's access, a removal and a restore end it at once, through the code that ends every other one, and open answers are cut. A new sign-in ends every session that the browser had before. If the store cannot end one of them, the sign-in fails and the browser keeps its cookies. Each session ends by itself, so of several, those that ended before the failure stay ended. The new session is ended too when the server notices that its answer did not go out: the connection was closed before, or it failed while the answer was written. The server cannot notice when an answer is lost after that. Such a session has a secret that no browser got, and ends after 8 hours.

**The cookies are `__Host-`, `Secure`, `HttpOnly` and `SameSite=Lax`.** With that prefix, a browser takes a cookie only from this host itself, so another subdomain cannot plant one. When there are two of one name, neither counts. `Strict` would drop the cookies on the way back from Google.

**The rule of a route says where the proof is.** A page takes the cookie alone and a call takes the bearer token alone. A page refuses a request that brings both. A call does not look at cookies. The handler of a page that needs a session does not see the cookie.

**A change has to come from a page of this Cloud.** Every request to a page that is not a GET needs an `Origin` header that is exactly the public address. The guard looks at it and not the route, so none can forget to. The guard is not made at all when a route makes a change with a GET. The one GET that makes something is the callback, where the state stands for the origin.

**The channel comes from the store.** The kind of the token says that a sign-in is one of a browser, and the decision about each right uses that. Nothing in a request can change it. The table had the channel already.

**Every answer to a browser forbids what a page does not need:** scripts, frames, forms to other sites, and keeping a copy. The pages have no script. The address of a page goes to no other site, because that of the callback has a code in it.

**A page leads on to Google, and no redirect does.** Browsers apply the rule for forms to the redirects behind them too. Google can send a browser on to the sign-in of the organisation, whose address nobody knows here, and a redirect would stop there.

**After a sign-in there is one place to go,** the start page. No address is taken from a request. There is one exception: a sign-in that began from the question of an AI tool leads back to that question ([ADR 0066](0066-how-a-person-lets-an-ai-tool-in.md)).

**Every refusal looks the same.** The page, the status and the headers do not say whether the account is unknown, removed or of another organisation. The log has the reason. A trouble at Google or here is something else and gets a 503. So does an answer of Google that says `temporarily_unavailable` or `server_error`, when it is about the attempt of this browser. When Google refuses the client itself, the log has Google's word for it.

**Google gets at most 8 codes at one time.** Anybody can bring a code, and each leads to a connection. The others wait for up to 10 seconds.

**Only `https://` addresses can have this, and `http://127.0.0.1` for a try on one computer.** The cookies are the same there. By [their documents](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Set-Cookie), browsers take a `Secure` cookie without HTTPS from localhost, and [Safari does not](https://webkit.org/b/281149). The documents do not name 127.0.0.1; a try with Chrome 159 there worked. When the cookie does not come back, the page says so and advises another browser or HTTPS.

## What lost

- **The secret in an environment variable or a setting.** Other processes can read the first, and a copy of the folder has the second.
- **A cookie without the prefix for a try on one computer.** Then two kinds of cookies would exist, and the weaker one could be left on by mistake.
- **A hidden token in each form.** It needs a place to be kept and can be forgotten in a form. Every browser that knows these cookies sends the origin.
- **Attempts in the store.** Anybody could fill it without an account.
- **Longer sessions that renew themselves.** An open browser on a shared computer would stay signed in.
- **An address to go back to after the sign-in.** Nothing needs it yet, and it is a way to send people to another site.

## Consequences

A restart of the server ends the attempts that are under way, and no session.

An installation with another public address needs a new address in Google's console and a new download of the file.

A proxy in front has to pass on `Origin`, `Cookie` and `Set-Cookie` as they are. Its own log can have the address of the callback, with a code that is used up and is worth nothing without the cookie.

Somebody who signs out here is still signed in at Google. The page says so, and Google asks for the account at each sign-in.
