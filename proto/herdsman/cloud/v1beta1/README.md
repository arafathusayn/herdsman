# herdsman.cloud.v1beta1

What Herdsman Cloud and its callers say to each other. It is a beta: a minor release can change it, and its notes say so. `make proto-check` compares it with `proto/beta.binpb`, apart from the stable contracts, so that no change goes by unseen. The stable one will be `herdsman.cloud.v1`, beside this one for a while.

These rules hold for every call. Tests in `sdk/cloud/v1beta1` and `internal/guard` check the shape of the messages; the rest is what a server has to do.

- **Address.** `POST https://<address>/rpc/herdsman.cloud.v1beta1.<Service>/<Method>`, as JSON or binary protobuf. Plain HTTP works on the same machine only. A Cloud never answers with a redirect, and a caller never follows one, because the body can hold a token too. A request has at most 1 MiB as it is sent, and an answer 4 MiB.
- **Person.** `Authorization: Bearer <access token>`. The calls before a sign-in take none: `Describe`, and all of `SessionService` but `WhoAmI`. A session belongs to the address that gave it. Its tokens go nowhere else, also when the Cloud moves. One process on a computer has the session of an address, because a renewal token works once. With Herdsman that is the daemon.
- **Changes** have an `operation_id`, which the caller makes at random. The same id with the same request does nothing twice and gets its answer again, with the rights of that moment. With another request it is refused as `operation_reused`. An id belongs to one person on one computer. The calls of `SessionService` have none, because what they take works once. `SendProjectRecords` has none, because each record counts once by itself.
- **A change of rights** answers with `Change`. It is in force at once, and `safe` says whether the archive outside the server has it too.
- **Secrets** are only in the messages of the sign-in. One of them is public to all who can reach the server: `BeginSignIn` gives the secret of the client for programs on a computer to everybody who names that client, when the server was given it. The secret of the client for browsers is in no answer. They and email addresses are marked with `debug_redact`. A log gets `Redacted(message)` of the Go SDK or single ids, and never a whole message, because the encoders of protobuf do not look at the mark.
- **Ids** that a Cloud makes have 1 to 200 ASCII letters, digits and `_-.:/`. A caller takes no answer with another one in it. Except for `clock_run_id`, none is empty.
- **Lists** are in the order that the call names, and ids and names compare byte by byte.
- **Pages.** `page_size` 0 is 100, and the most is 500. A page can have fewer rows, because the server ends a page before the answer gets too large. Only an empty `next_page_token` is the end. When a single row does not fit, the call fails with `invalid` and the field that has to ask for less, such as `period`. A `page_token` counts for the call, the person, their rights and the whole question, which is every field but `page_size` and `page_token`. When one of these changed, the call fails with `list_changed`, and the list starts again. New data can come between two pages of usage: each page is from one moment, and all of them together are not.
- **Times** are whole milliseconds since 1970 in UTC, with `_ms` in the name. Days are `2026-12-29`. The only floating point is the percentage of a limit, as the AI tool gives it.
- **What is new to you.** Ignore a field, a part and a failure code that you do not know. A server refuses the value 0 of an enum and a value that it does not know. A caller shows such a value as unknown. A field that can be missing says so.

## Failures

Each failure has the code of the binding and a `herdsman.core.v1.Error` whose `code` says more. `Hint` can come with it.

| `code` | Binding | Meaning | The same call again |
| --- | --- | --- | --- |
| `denied` | `permission_denied` | It does not exist, or it is not yours. Nobody is told which: message and size are the same each time | no |
| `not_signed_in` | `unauthenticated` | The access token does not count. At `Renew` and `Extend`: the session has ended | after one renewal |
| `proof_refused` | `unauthenticated` | The provider's token or the challenge was not taken. A renewal token stays good | no |
| `invalid` | `invalid_argument` | `Hint.field` can never be right | no |
| `exists` | `already_exists` | The name or the repository is taken | no |
| `operation_reused` | `failed_precondition` | The `operation_id` came with another request | no |
| `last_platform_admin` | `failed_precondition` | The Cloud would have no Platform Admin | no |
| `still_admin` | `failed_precondition` | Dismiss the Project Admin first | no |
| `not_removed` | `failed_precondition` | The person has to be removed first | no |
| `list_changed` | `aborted` | The `page_token` does not count any more | from the first page |
| `too_many` | `resource_exhausted` | Asked too often | after `Hint.retry_after_ms` |
| `full` | `unavailable` | No room for new content. Ends, removals and purges still work | after `Hint.retry_after_ms` |
| `closed` | `unavailable` | Restored from a copy, and not open yet | after `Hint.retry_after_ms` |
| `unavailable` | `unavailable` | It can pass. Nothing was done | after `Hint.retry_after_ms` |
| `unimplemented` | `unimplemented` | This server does not have the call. Nothing was done, and nobody was asked to sign in | no |

A failure without such a code is from something between the two, such as a proxy. Then nobody knows whether the call was done. The one exception is `unimplemented` in an error of the binding itself: that server does not have the call. A plain 404 is not that. The same holds for a code that you do not know, and for an answer that breaks off or lacks what it has to have. The answer to a change has every part that its message names, also when `safe` is false. Once one try of a change can have arrived, a refusal of a later try says nothing about the first: the change itself can have taken away the right to it. The Go SDK keeps this as `ErrMayBeDone`. A call with an `operation_id` can go out again. One with a token that works once goes out again only after `too_many`, `full`, `closed` or `unavailable`, or when nobody was reached.

## Adding to it

Tasks and connections to task tools come as `TaskService` and `ConnectionService` in files of their own, each with a name in `DescribeResponse.parts`. An older server answers their calls with `unimplemented`, and an older caller ignores the names, so no message here has to change.

Every new call needs an entry in `internal/cloud/surface/rpc/actions.go`, or a test fails. After a change, run `make proto proto-beta`, and `go test ./cloud/v1beta1 -update` in `sdk`.
