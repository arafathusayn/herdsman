# A lock that stayed behind

The courier and the card watch of a route each make a folder in the route's inbox while they run:

| Service | Its lock | What it says when the lock is there |
|---|---|---|
| `herdsman message courier` | `courier.lock` | "courier lock exists" |
| `herdsman message card-watch` | `watch.lock` | "watcher already owned" |

The folder keeps a second one from starting. When a service is killed, or the computer loses power, its folder stays. The next one then refuses to start and exits with code 2.

**The message does not prove that the lock is a dead one.** The same message comes when the other service is alive and well. So look first.

## Look whether that service runs

Look for the service that the message is about. A courier that runs says nothing about the card watch. Do this on every computer that uses the inbox:

```sh
ps -eo pid,command | grep '[h]erdsman message'
```

- A line that ends in `message courier` or `message card-watch` can also belong to another route.
- A program with another name than `herdsman` is not in the list. If you have renamed yours, look for that name.
- The refusal names the process that made the lock, when the lock says so. A number alone proves nothing, because the system gives numbers again.

If the service for this inbox runs, everything is in order: leave the lock where it is. If you are not sure, leave it too.

## When you must not remove it

Leave the lock alone when one of these files is there. The inbox belongs to the daemon then, or is on its way to it:

- `state/owner.json` in the inbox
- `state/adopting.json` in the inbox
- `owner.json` in the lock's own folder

Leave it alone too when the process in `pid` is the daemon, or when the folder holds anything else than `pid`.

## Remove it

1. Make sure that nothing starts in the meantime: no `herdsman up` or `herdsman resume` of this route, no service by hand, and no move of the route to the daemon.
2. Go to the inbox. It is the folder that the refusal names, without the last part.
3. Look once more, right before you remove anything. The process in `pid` must be the one that you have looked for, and none of the files above may be there:
   ```sh
   ls -l courier.lock state/owner.json state/adopting.json
   ```
   ```sh
   cat courier.lock/pid
   ```
   It is fine when the two files in `state` are not found, and when there is no `pid`.
4. Remove the lock. Skip the first command when there is no `pid`:
   ```sh
   rm courier.lock/pid
   ```
   ```sh
   rmdir courier.lock
   ```

For the card watch, write `watch.lock` instead of `courier.lock`. If `rmdir` says that the folder is not empty, stop: something else is in it. Do not remove any other lock in the inbox this way.

## Start the service again

Go to the pane that showed the refusal. First see whether its shell still has the settings of the route:

```sh
echo "$HERDSMAN_INBOX"; echo "$HERDSMAN_PREFLIGHT"
```

The first line must be the inbox, and the second one the file `setup.json` in it. Then run the command that is above the prompt once more, exactly as it stands there, and leave it running. The route does not have to be stopped for this.

If that pane is gone, or its settings are, for example after a restart of Herdr, stop the route and resume it. A stop closes the panes of the route and ends its agents, and the new agents do not keep their conversation. So save your work first, and look whether one of those panes is still needed.

```sh
herdsman stop <route>
```

Resume only when the stop has succeeded:

```sh
herdsman resume <route>
```
