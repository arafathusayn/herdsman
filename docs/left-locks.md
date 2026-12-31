# A lock that stayed behind

The courier and the card watch of a route each make a folder in the route's inbox while they run: `courier.lock` and `watch.lock`. Such a folder keeps a second one from starting. When a service is killed, or the computer loses power, its folder stays. The next one then refuses to start and exits with code 2:

- The courier says "courier lock exists".
- The card watch says "watcher already owned".

**The message does not prove that the lock is a dead one.** The same message comes when the other service is alive and well. So look first.

## Look whether the service runs

Do this on every computer that uses the inbox:

```sh
ps -axo pid,command | grep '[h]erdsman message'
```

A line that ends in `message courier` or `message card-watch` can also belong to another route. The refusal names the process that made the lock, when the lock says so. A number alone proves nothing, because the system gives numbers again.

If a service for this inbox runs, everything is in order: leave the lock where it is. If you are not sure, leave it too.

## When you must not remove it

Leave the lock alone when one of these files is there. The inbox belongs to the daemon then, or is on its way to it:

- `state/owner.json` in the inbox
- `state/adopting.json` in the inbox
- `owner.json` in the lock's own folder

## Remove it

Make sure that nobody starts the route at the same time. Go to the inbox, which is the folder that the refusal names, without the last part. For the courier, run these two commands. The first one fails when there is no `pid` file, and that is fine:

```sh
rm courier.lock/pid
```

```sh
rmdir courier.lock
```

For the card watch, the folder is `watch.lock`. If `rmdir` says that the folder is not empty, stop: something else is in it. Do not remove any other lock in the inbox this way.

## Start the service again

Go to the pane that showed the refusal. Its shell still has the settings of the route, and the command is right above the prompt. Run the same command again there, and leave it running. The route does not have to be stopped for this.

If that pane is gone, or Herdr was restarted since, its settings are gone too. Then stop the route and resume it:

```sh
herdsman stop <route>
```

```sh
herdsman resume <route>
```

The agents start anew then.
