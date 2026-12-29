# 0052: Where the keys of the Cloud are

Status: accepted

## Context

The Cloud calls a task tool with the personal key of the person who asks. Such a key can do in the tool all that its person can do, and in some tools it never ends. A copy of the database, a line in a log or an adapter with a mistake must not give one away.

## Decision

**A key is stored encrypted, for one place.** The place is the installation, connection, person, tool, account, purpose and version. AES-256-GCM binds the key to all of them, so a row that is moved or put back from an earlier time does not open.

**The master key comes from a private file or from an open descriptor.** The file has to lie outside the folder of the data. An argument, a variable of the environment or a setting can be read by others, so none of them is offered. This is stricter than the first design of the Cloud, which took it from the environment. The database has only a name made from the master key, which tells a wrong one at the start.

**A new master key takes over in one transaction.** The server starts with both keys. Stopped at any point, one of the two is the right one, and the next start with both goes on.

**A key that comes out of the vault is a value that cannot be printed.** Only a package that imports `internal/cloud/secret` can read it, and a test names those packages.

**`internal/cloud/transport` is the only way out.** The manifest of a tool names one host and the operations. An adapter chooses an operation and gives values. The transport adds the key and sends the request:

- by https on port 443, without a redirect or a proxy;
- to an address that it has checked itself. An address that is not public is refused;
- within limits for time, size and open requests, and within what the tool allows. The caller says whose allowance it is: that of a connection, or that of a person in a tool that counts all keys of one person together.

**A request is sent once.** The transport repeats nothing. Go's library would send a question again by itself when a kept connection breaks, so that is switched off. Such a question fails, and the caller can ask again.

**We count only what we send ourselves.** The limit is the one in the manifest, for each payer. A request counts from its reservation until one whole period after its end, because the tool can have counted it at any moment in between. Only a request that was not sent is given back. No answer changes the count or the limit.

**An answer can only ask for a pause.** That is a "too many", a time to wait, or "nothing left" with the time of the next beginning. A pause is bounded, holds also for what was reserved before it, and never gets shorter.

Other programs of the same person use the same allowance, and we do not see them. Then the tool answers "too many", nothing was changed, and we pause. This is on purpose. For the same reason, somebody with a smaller plan than the manifest assumes sees pauses, and not a limit that we have learned.

**A change whose answer is missing is unclear, not failed.** That is an answer of its own, because a second try could do it twice. A change always gets a new connection. A kept one can be closed by the tool at the wrong moment, which would be unclear each time.

**A report of a tool is checked over its bytes as they came.** One with a signed time has to be fresh. The last ones are remembered by their content, because a number in a header is not signed.

### The master key in a container

- **A secret that the host mounts as a file.** The file has to be a regular one with mode 0400 or 0600, and belong to the user of the server or to root. Some hosts mount a link, or a file that a group can read. Then the start command opens it: `3</run/secrets/master` gives it as descriptor 3.
- **A host that knows only variables.** The start script passes the value on through a named pipe, which keeps nothing on the disk, and takes it out of the environment of the server:

```sh
dir=$(mktemp -d) && mkfifo -m 600 "$dir/master" || exit 1
printf '%s\n' "$MASTER" >"$dir/master" &
exec 3<"$dir/master"
rm "$dir/master" && rmdir "$dir"
unset MASTER
exec "$@"
```

`printf` has to be the one inside the shell, as it is in `sh`, `dash` and `bash`: a program would show the key among its arguments. A here-document (`<<`) and a here-string (`<<<`) are not safe, because many shells write them to a temporary file. The server takes the place of the script, so it gets the signals of the host. The host still has the variable, so this way is weaker than a mounted file.

## What lost

- **The master key in the environment.** It is what most hosts offer, but child processes and tools for watching a server can read it.
- **A second key for each row, encrypted by the master key.** It would make the change of the master key shorter. There are some hundred rows, so it is short already.
- **The key given to the adapter.** Then each adapter would have to be trusted with it.
- **The count that the tool gives with each answer.** Answers overtake each other, get lost and belong to different periods. To rebuild the tool's count from them needs many rules, and each mistake sends too much.
- **HTTP/2.** The library may send a request again there, and can write headers to a log.

## Consequences

Who has the server's memory, or both the data and the master key, has the keys.

Without the master key, everybody has to connect again.

After a change of the master key, the old encrypted keys can stay in free parts of the database file and in its log until the file is rebuilt. Copies of the file keep them as well. They open with the old master key. So the store has to overwrite what it deletes and to empty its log, and whoever changes a master key because somebody else has seen it also has to have the keys of the tools made anew.

The count is in the memory of one server. After a restart it begins at nothing, and until one period has passed, the tool may have to say "too many".

A server that reaches the internet through a proxy, or only through NAT64, cannot reach a task tool.

A tool that signs no time can have an old report repeated after a restart. That causes an early read and nothing else.
