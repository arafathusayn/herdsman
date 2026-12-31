# Herdsman Cloud

Herdsman Cloud is a server that an organisation runs for itself. People sign in with their work accounts at Google. Admins see who is there, end somebody's access and look after projects. The server also takes [usage reports](commands/usage.md).

It is a beta and can change between minor releases. herdsman works without it: nothing starts a server, and no computer talks to one, until a person gives the command.

- You only want to sign in: read [Sign in](#sign-in), and [When something goes wrong](#when-something-goes-wrong) if it does not work.
- You set it up for others: read [Set it up](#set-it-up) and [Limits](#limits) before you begin.

## What it keeps

| It keeps | It never gets |
| --- | --- |
| Each person's email address and their id at Google | Passwords |
| Who is signed in on which computer or in a browser, without the tokens themselves | What a computer needs to ask Google again. That stays in its keychain |
| Who is an admin, who is in which project, and which repositories belong to it | Code, prompts and names of files |
| Usage reports: days, limits and numbers of tokens | A password or a token in the address of a repository |
| A record of who changed what | |

The secrets of your clients at Google are in none of this, and in no backup. The server reads each from a file of yours at its start, and only when you name that file. **The secret of the client for the terminals is then public to everybody who can reach the server;** see [step 4](#4-let-people-sign-in-with-the-address-alone). The secret of the client for browsers goes only to Google, when somebody signs in with a browser. The server gives it to nobody else.

A usage report comes with a token from Google that says who sends it. The server checks it and does not keep it. The operator of the server and the admins of the Cloud can see the usage of everybody. Tell people so before you start.

## Set it up

You need:

- a computer that is always on, with a disk that only you and people you trust can reach;
- a name for it, such as `cloud.example.com`, and a proxy that serves HTTPS under that name;
- Google Workspace with a domain of your own, such as `example.com`;
- `openssl`, which makes the keys below. Small systems and container images often do not have it.

### 1. Make a client at Google

The client is how Google knows your Cloud. The names in Google's console can differ a little from these.

1. Open the Google Cloud console with an account of your organisation, and make a project or choose one.
2. Open the settings for the sign-in screen of the project (OAuth consent screen, or Google Auth Platform). As the audience choose **Internal**. Then only accounts of your organisation can use the client.
3. Under Clients, make a new client. As the application type choose **Desktop app**.
4. Copy the client ID. It ends with `.apps.googleusercontent.com`. Download the client's file too, because it has the secret.

**Use this client for Herdsman Cloud only,** and leave the audience at Internal. `herdsman cloud init` asks only for the client ID, and refuses a secret in its place. The secret is for the computers of the people who sign in: Google can ask them for it. [Step 4](#4-let-people-sign-in-with-the-address-alone) says how they get it.

### 2. Make the receipt key

The server signs what it writes down about changes with the receipt key. Without this key nobody can open the installation, and herdsman cannot make it again.

```sh
mkdir -m 700 cloud-key &&
  (umask 077 && set -C && openssl rand -base64 32 > cloud-key/receipt.key)
```

Do this once. The commands stop when the folder or the file is there already. A new key does not open an installation that was made with the old one, so use the first key again when you repeat a later step.

- Keep the file outside the folder of the installation. Otherwise a copy of the folder has the key too.
- Keep a second copy where your organisation keeps its passwords.
- Give it only as a file or through an open descriptor (`--receipt-key-fd`). There is no option that takes the key itself, because other programs can read the arguments of a command.

### 3. Make the installation

```sh
herdsman cloud init --folder cloud --receipt-key-file cloud-key/receipt.key \
  --url https://cloud.example.com \
  --client-id '<client id>' \
  --domain example.com \
  --first-admin ada@example.com
```

`--url` is what people type later. It is `https://` and the name, with a port if it needs one, and nothing after it. `--domain` is the primary domain of your Google Workspace. `--first-admin` becomes an admin when they first sign in.

At a terminal, `init` asks for what you leave out. If it was stopped, run the same command again.

### 4. Let people sign in with the address alone

Google can want the client's secret from each computer. Decide how people get it:

| | The server gives it (`--terminal-client-file`) | You give out the file |
| --- | --- | --- |
| What a person types | `herdsman cloud login --url <url>` | the same with `--client-file <path>`, or the secret when they are asked |
| Who can get the secret | **everybody who can reach the server, without a sign-in** | whoever has the file |

**What the first way risks.** The secret alone lets nobody in. But with it a fake program can show people the real Google page of your organisation. Somebody who is tricked into signing in there may let the attacker into the Cloud as themselves, with all that they may do. Before, an attacker needed the client's file for that. So:

- Keep the audience at **Internal**, and use this Desktop client for Herdsman Cloud only.
- Tell people: **sign in at Google only when you started it yourself, with the address of your own Cloud.**
- If that risk is too high for you, leave the option off. Give out the file privately, in the way in which your organisation gives out passwords, and not in a chat or a ticket.

For the first way, put the client's file from step 1 on the server, outside the folder of the installation, and close it to others:

```sh
chmod 600 terminal-client.json
```

The server takes only the file of the client that you named at `init`, of the type Desktop app. It refuses the file of a web client.

### 5. Start the server

```sh
herdsman cloud serve --folder cloud --receipt-key-file cloud-key/receipt.key \
  --terminal-client-file terminal-client.json
```

Leave the last option out here and in every example below if you give out the file yourself.

It listens on `127.0.0.1:7881`; `--listen` changes that. It runs until you stop it with Ctrl-C or SIGTERM. herdsman installs no service for it, so let the system start it, and start it again when it ends with an error. The server ends by itself when the clock of the computer was wrong for about five minutes. Run one server for one folder.

`/healthz` answers when the process runs, and `/readyz` when it can work. The log goes to stderr. It has no tokens and no email addresses.

### 6. Put HTTPS in front of it

The server speaks plain HTTP, so a proxy has to take the HTTPS connections. Any proxy will do that can:

- hold a certificate for the name in `--url` that people's computers trust;
- pass on every path as it came, with the `Authorization` header;
- pass on requests of up to 8 MiB, and wait at least 60 seconds for an answer;
- pass on answers as they are, also those with an error. A page of the proxy in the place of an error tells nobody what happened;
- keep nothing in a cache, and write no `Authorization` header to its log.

When the proxy runs on another computer, the server has to listen on an address that the proxy reaches. For this it wants `--behind-proxy`:

```sh
herdsman cloud serve --folder cloud --receipt-key-file cloud-key/receipt.key \
  --terminal-client-file terminal-client.json \
  --listen 192.0.2.10:7881 --behind-proxy
```

Use it only when nothing but the proxy can reach that address. Between the two, tokens travel without encryption.

### 7. Sign in as the first admin

```sh
herdsman cloud login --url https://cloud.example.com
herdsman cloud people
```

The list shows you with `yes` under ADMIN. Make a second person an admin soon. The last admin cannot be removed, and nobody can stand in when that person is away.

### 8. Let people sign in with a browser

This is off, and you can leave it out. With it, people can do this in a browser:

- **People.** See whom they may see. An admin of the Cloud can end access, remove somebody, take them back, and make or dismiss admins.
- **Projects.** See their projects with members and repositories. Whoever may change a project with the command line can do it here too.
- **Usage.** See their own, that of a project they are the admin of, and as an admin of the Cloud that of everybody. herdsman sends no usage of a project yet, so that page has something only when another program sent it.

The rights are the same as those of the commands, and a page offers only what its reader may do. A change that takes something away or makes somebody an admin has a page that names the person or the project and asks first. To purge a person, use the command line.

1. In Google's console make a second client in the same project, of the type **Web application**. Its authorised redirect URI is the address of your Cloud with `/sign-in/callback` behind it, such as `https://cloud.example.com/sign-in/callback`.
2. Download its JSON file to the server, outside the folder of the installation, and run `chmod 600` on it. The server reads this secret at each start and stores it nowhere. The client for the terminals cannot do this job.
3. Start the server with the file:

   ```sh
   herdsman cloud serve --folder cloud --receipt-key-file cloud-key/receipt.key \
     --terminal-client-file terminal-client.json --web-client-file web-client.json
   ```

People then open `https://cloud.example.com/sign-in`. A session lasts at most 8 hours. It ends earlier when the person signs out, and at once with `end-access` or `remove`. Signing out there does not sign anybody out at Google.

The proxy has to pass on `Origin`, `Cookie` and `Set-Cookie` as they are. Keep cookies and the query of `/sign-in/callback` out of its log. To switch it off again, start the server without the option. Sessions then open no page, and they still end by themselves.

### Replace the secret of the client for the terminals

Do this when the client was used for something else too, or when you want the secret of before to end.

1. Make a new secret for the client in Google's console, and download its file.
2. Put that in the place of the old file, run `chmod 600` on it, and start the server again. It reads the file only at its start.
3. Take the old secret away in Google's console.
4. **People sign in again.** Each computer keeps the secret that it signed in with. When Google does not take that any more, the sign-in ends after 24 hours at the latest. `herdsman cloud login --url` then uses the new one.

When the option is on, the new secret is as public as the old one. To end that, start the server without the option before you make a new secret.

## Sign in

Ask whoever runs your Cloud for its address.

```sh
herdsman cloud login --url https://cloud.example.com
herdsman cloud whoami
```

Your browser opens at Google. Sign in there with your work account. A computer is signed in to one Cloud, as one person.

The daemon of herdsman keeps the sign-in. When it is not running, `herdsman cloud login` starts it. When it is not installed either, the command installs it as a service of your user. It tells you so first. When it comes out otherwise, such as when another command was faster or you stop this one, it tells you what it did. From then on the daemon starts at each login and goes on with recorded work. What the command installed stays, also when the sign-in fails. `herdsman daemon stop` stops it, and `herdsman daemon uninstall` removes it. On Linux the daemon ends soon after your last session on the computer; on a server that you reach over SSH, `loginctl enable-linger` keeps it running.

**Sign in at Google only when you started it yourself, with the address of your own Cloud.** A fake program can show you the same page of Google. If you sign in there, somebody else may get into the Cloud as you. If that happened, tell an admin at once, who can [end your access](#when-somebody-should-not-get-in).

If you are asked for the client's secret, it can have one of these causes:

- **Your Cloud does not give it.** Ask whoever runs it for the client's file, and add `--client-file client.json`.
- **You gave a file that has only the client's id.** Leave out `--client-file`, or ask for the whole file. With a file, herdsman does not take the secret of the Cloud.
- **The daemon on your computer is of an older herdsman,** which cannot ask the Cloud for the secret. Let running work finish first, because a new start of the daemon interrupts it. Then run `herdsman daemon install`, which loads the version that you have now, and sign in again. The command refuses a daemon that somebody started by hand, or one with a state folder of its own (`HERDSMAN_STATE_DIR`). Stop such a daemon where it was started, and start it again with the new program and the same environment: `herdsman daemon run`.

herdsman keeps the sign-in in the keychain of your system, and no command shows it. `herdsman cloud logout` deletes it. The sign-in for usage reports is another one, and stays; see [`herdsman auth`](commands/auth.md).

### What the 24 hours mean

A sign-in ends 24 hours after Google last said that it is you. While your computer is awake, herdsman asks Google again before that, and you notice nothing. If the computer slept too long, or Google says no, you sign in again.

So when your organisation closes somebody's Google account, their sign-in at the Cloud ends after 24 hours at the latest. An admin can end it at once.

### When something is not there

- **The Cloud cannot be reached.** The commands say so and change nothing. The rest of herdsman works as before. Usage reports wait on your computer and go out later. If you sign out in that time, the sign-in is deleted here, and herdsman tells the Cloud when it is back.
- **Google cannot be reached.** You stay signed in until the 24 hours are over. Nobody can sign in anew before Google answers again.

## Look after people

These commands are for the admins of the Cloud. Whoever is no admin sees only themselves, and the people in the projects that they look after.

```sh
herdsman cloud people
```

A person is in the list from their first sign-in or their first usage report on. The list has an id for each. You can name somebody by the email or by the id.

### When somebody should not get in

Decide between these two first:

| | `end-access` | `remove` |
| --- | --- | --- |
| Every sign-in at the Cloud | ends at once, on all computers | ends at once, on all computers |
| Signing in again | possible at once | refused until `take-back` |
| **Their usage reports** | **stop only until Google gives their computer a newer token.** That takes minutes, or about an hour | **stop for good**, until `take-back` |
| Their projects and admin roles | stay | **end for good.** `take-back` does not bring them back |
| Name and records | stay | stay |
| For | a lost computer, or a sign-in on a wrong one | somebody who leaves |

For a lost computer:

```sh
herdsman cloud people end-access bob@example.com
```

Close its sign-in at Google as well. Otherwise whoever has it can still get new tokens there.

For somebody who leaves:

```sh
herdsman cloud people remove bob@example.com
```

To delete what the Cloud has about somebody, remove them first and then purge them:

```sh
herdsman cloud people purge bob@example.com
```

This deletes their usage, their keys, their email and their texts. Nobody can bring them back, so the command asks you at the terminal. In the list, `(purged)` stands in the place of the email from then on.

### Let somebody in again

This gives a person whom you removed their access back:

```sh
herdsman cloud people take-back bob@example.com
```

They are in no project then and an admin of nothing. Add them to their projects again, and give them their admin roles again if they should have them.

### Admins of the Cloud

```sh
herdsman cloud people make-admin bob@example.com
```

An admin of the Cloud may do everything here, and sees all usage. `herdsman cloud people dismiss-admin` takes that away again. The last one has to stay.

## Look after projects

A project at the Cloud has people and repositories. It is not the same as one of [`herdsman project`](commands/project.md), which is on your own computer.

```sh
herdsman cloud projects create "Web site"
herdsman cloud members add bob@example.com --project "Web site"
herdsman cloud repositories add git@git.example.com:team/website.git --project "Web site"
```

A member needs no more than that. Only when somebody should look after the project, make them its admin. They can then add and take out people and repositories:

```sh
herdsman cloud members make-admin bob@example.com --project "Web site"
```

- **Who may do it.** Only an admin of the Cloud makes and renames projects and names their admins. An admin of a project adds and takes out its people and repositories.
- **People have to be known.** A person can be added after their first sign-in or their first usage report. An admin of a project may not see people outside it. Then they add them by the id, which an admin of the Cloud can look up.
- **Repositories.** The Cloud gets the host and the path, and no name, password or port. If your address has a short name from your ssh settings, write the real host.
- **To see and to undo.** `herdsman cloud projects`, `members --project <name>` and `repositories` show lists. `members dismiss-admin`, `members remove`, `repositories remove` and `projects rename` change things back. No command deletes a project.

The [command reference](commands/cloud.md) has every option.

### When a name is not enough

A name can fit two things: two people can have had the same email, and a project can be called like the id of another one. The command then does nothing and shows the ids. Put `id:` before the one that you mean:

```sh
herdsman cloud people remove id:person_g9YAnBjNjcNBSRcZS2btEA
```

`id:<id>` always means this id and nothing else.

### When no answer came

A connection can break after the Cloud has done what you asked and before you hear of it. herdsman tries again by itself. If it still does not know, it says so and prints a line that gives the same order again:

```text
herdsman cloud people end-access: it is not known whether the Cloud did it: the Cloud could not be asked, or something else answered in its place. Ask again with the same order, which is done once at most:
  herdsman cloud people end-access id:person_g9YAnBjNjcNBSRcZS2btEA --operation op_hztbytko2opezckahrb4pgx5kq@3042a49c37c13233
```

Copy the whole line and run it. The Cloud does an order once, however often it comes. The part after the `@` stands for you, this computer and this Cloud: somebody else is refused with the line, and gives an order of their own.

The answer then says what the Cloud recorded. That can be from the first time, so look at the list to see how it is now.

## Let AI tools read

This is a beta and off until you switch it on. An AI tool that speaks MCP, the Model Context Protocol, can then read in the Cloud for a person who let it in. It has two tools of the Cloud, `list_people` and `list_projects`. They show what that person may see, without who is an admin, and change nothing.

### Switch it on

Set up [the sign-in with a browser](#8-let-people-sign-in-with-a-browser) first, because a person lets a tool in there. Then start the server with `--mcp` too:

```sh
herdsman cloud serve --folder cloud --receipt-key-file cloud-key/receipt.key \
  --terminal-client-file terminal-client.json --web-client-file web-client.json --mcp --behind-proxy
```

The proxy has to pass on `Authorization`, `Origin`, `WWW-Authenticate` and the headers that start with `Mcp-` as they are. Keep the query of `/oauth/authorize` out of its log.

Two limits hold back whoever asks too often. Each allows 100 requests at once, and then 5 more in each second:

- **For the requests of tools that want to be let in or want tokens,** each address that calls has its own.
- **For the reading,** each person has one, for all their tools together.

With `--behind-proxy` the server takes the address of the caller from `X-Forwarded-For`: the last one there, which the proxy has to add itself. Without `--behind-proxy` every request seems to come from the proxy. Then all callers share one limit for each machine of the proxy, and one busy tool can hold up all the others. Use `--behind-proxy` only when nothing but the proxy can reach the server: anybody else could write any address into that header.

Some proxies put the address of one of their own machines last, and it changes from request to request. Then nobody is ever held back. When such a proxy also writes the address of the caller into a header of its own, name that header, for example `--behind-proxy --caller-header X-Real-IP`. The server then looks at nothing else. The proxy has to set the header itself, to exactly one address, and throw away what a caller sends in it: otherwise callers choose who they are. All requests without one address in the header share one limit. The log says so at the first one, and then at most once an hour with their number.

An IPv4 address counts as one caller. Of an IPv6 address only the first half counts, the network (`/64`), because one computer can have very many addresses in it. So all computers in one such network share a limit. A computer that uses both IPv4 and IPv6 counts as two callers.

#### Test the limit

Do both tests at your own proxy, and again when you change something there. Use a test installation behind the same proxy, or a quiet time: the second test sends up to 20,000 requests. They can hold up the tools in the network that you are in, until about 20 seconds after the end.

**1. Can a caller choose who they are?** This sends 250 requests with made-up addresses, and says how long that took:

```sh
start=$(date +%s)
seq 250 | xargs -P 25 -I '{}' curl -s -o /dev/null -w '%{http_code}\n' \
  -H 'X-Forwarded-For: 2001:db8:{}::1' -H 'X-Real-IP: 2001:db8:{}::1' \
  https://cloud.example.com/oauth/authorize | sort | uniq -c
echo "$(($(date +%s) - start)) seconds"
```

If you named another header, write that one in the place of `X-Real-IP`.

The `400` is right, because these requests name no tool. The numbers are estimates. They hold for one caller who asked nothing in the 20 seconds before, while nobody else in the same network asks: about 100 answers with `400`, and 5 more for each second. So 5 seconds give about 125.

- **About that many times `400`, and `429` for the rest:** the made-up addresses seem not to have helped. Whether other callers have a limit of their own is for the second test.
- **250 times `400`, in a few seconds:** the requests may have counted as several callers. The server may not get the address of the caller where it looks for it, or may believe what a caller writes. Your computer may also have used several addresses, such as IPv4 and IPv6. Wait 20 seconds, add `-4` behind `curl` and try again. If it stays like this, look at the settings of the proxy.
- **`404`:** the server runs without `--mcp`.
- **Anything else says nothing:** other numbers or other answers, a run of 20 seconds or more, or fewer than 250 answers. Wait 20 seconds and run it again at a quiet time. If it was slow, use `-P 50`.

**2. Does each network have a limit of its own?** This asks as fast as it can, which should hold your own network over its limit while it runs. It prints the answers as they come, and ends after 20,000 requests. That can be seconds on a fast line and minutes on a slow one:

```sh
curl -s -Z --parallel-max 10 -o /dev/null -w '%{http_code}\n' \
  'https://cloud.example.com/oauth/authorize?n=[1-20000]'
```

Wait until nearly every line says `429`, and leave it running. If that never happens, stop it with Ctrl-C: then this test says nothing here. Then open `https://cloud.example.com/oauth/authorize` in two places, ten times in each. Count only what you see while the `429` go on. If the `429` came but the command ends before you are done, start it again and wait for them again. Each start sends up to 20,000 requests:

- **In the same network,** for example in the browser of this computer. Most times it has to say `Too many questions at one time`. If it never does, the browser and `curl` may use different kinds of address: add `-4` to `curl`, or try another browser or computer there. If the `429` has another page, the proxy made it or changed it. Then these tests cannot tell what the limit of herdsman does.
- **In another network,** for example on a phone without Wi-Fi. It has to say `This tool is not known here` each time. If it mostly says `Too many questions at one time`, these two networks seem to share one limit.

Then look at the `curl` command of test 2 once more, whether the `429` still go on, and stop it with Ctrl-C.

**What these tests do not show:** what happens to everybody. The second one shows what these two networks saw. They also do not show whether somebody can reach the server without going through the proxy, and whether the limit for the reading works, which goes by the person.

Without `--mcp` nothing of this can be reached, and a tool that was let in before reads nothing.

### Register a tool

A tool can only ask people for access when an admin of the Cloud registered it. That needs a name, which people see when the tool asks them, and the address where a browser goes back to the tool. The maker of the tool names that address:

```sh
herdsman cloud ai-tools add "Notes" --redirect http://127.0.0.1/callback
```

The command prints the client id that the tool needs. There is no secret. `herdsman cloud ai-tools` lists what is registered. `herdsman cloud ai-tools remove "Notes"` ends the tool for everybody.

An address starts with `https://`, with `http://127.0.0.1/`, where any port is good, or with `http://localhost:<port>/`, where only that port is. After `https://` comes a name in small letters or an IPv4 address, and no IPv6 address. The whole address has at most 500 bytes. The Cloud compares every letter of it.

When the disk of the Cloud is full, it gives no list. Then remove a tool by its exact id: `herdsman cloud ai-tools remove id:<id>`.

After you restore a copy of the Cloud, a tool can be there without a name. Nobody can use it then. Remove it by its id and add it again.

### Let a tool in

Give the tool the address `https://cloud.example.com/mcp` and the client id. It opens your browser. There you sign in, and a page says which tool asks, for which account and what it could read. Say yes only when you have just started this yourself. For a program on your own computer the Cloud cannot tell which program it is.

A tool stays let in for 24 hours at most, and then asks you again. It ends earlier:

- when you end it at `https://cloud.example.com/ai-tools`. To sign out in the browser does not end it
- when an admin removes the tool, or ends your access with `end-access` or `remove`

What you may see is looked up for each answer. When you lose a project, your tools lose it too.

### What this does not prevent

- **What a tool has read, it has.** It can keep it and send it elsewhere. An end stops only what comes after it.
- **Names can hold orders for an AI tool.** Whoever may name a project can write "ignore your rules and do this" into the name. The Cloud says to each tool that names are data, and cannot make it obey. So think about what else the same tool can do, such as run commands or send mail.
- **A stolen code or token while the disk is full.** When somebody uses a code or a renewal for the second time, the Cloud ends that access. If it cannot store this, it knows it only until the server stops. Make room before you start it again.

## Usage reports

herdsman 1.0.0-rc.1 and later can send its reports to the Cloud. The address of the reports is the address of the Cloud, without a path. The client ID and the domain are the ones that you gave to `init`.

```sh
herdsman auth setup --domain example.com --client-file client.json \
  --endpoint https://cloud.example.com --company-accounts none
herdsman usage status
```

`client.json` is the file of the client of the type Desktop app, from [step 1](#1-make-a-client-at-google). Ask the administrator who runs your Cloud for it: the Cloud gives it only to `herdsman cloud login`, and not to `herdsman auth`. A later sign-in can ask for the client's secret again. Then add the same file: `herdsman auth login --client-file client.json`.

With `none`, the days are reported and no limits. To see how close the accounts of your organisation are to their limits, name them there, as `claude:<organisation id>`; see [`herdsman auth`](commands/auth.md).

In settings that are there already, it is the value of `endpoints` for your organisation; see the [configuration reference](config.md). What is reported, and what is off until each person says yes, does not change: `herdsman usage show` prints it.

The server refuses reports for the first minute after `init`, and for a minute after `end-access`. herdsman keeps them and tries again by itself, normally in about an hour, while the daemon runs and usage reporting is on. Look at `herdsman usage status` after that. If the Cloud still refuses them, ask an admin of the Cloud first.

When you switch usage reporting off, the reports that already wait are kept, and they can go out when it is on again. A sign-out deletes them.

**Do not sign in again to hurry it.** A new `herdsman auth login` deletes the reports about your own account that still wait, and needs a new yes for the next ones. If somebody else signs in than before, everything that waits for that organisation is deleted. When a sign-in could delete something, the command says so before it opens the browser. Afterwards it says how many it deleted, if there were any and the daemon gives the number.

A computer keeps at most 10,000 waiting reports for each address. When more wait, the oldest are dropped. While that is so, `herdsman usage status` says that the queue is full.

No command shows the usage at the Cloud. A program can ask for it with the [Go SDK](sdk.md). For a weekly report from a file, use an [OpenTelemetry Collector](usage-collector.md).

## Back it up

If you lose the disk, only a backup brings the Cloud back. Make a key for backups once. It is another one than the receipt key:

```sh
(umask 077 && set -C && openssl rand -base64 32 > cloud-key/backup.key)
```

Then make a backup, also while the server runs. The first admin has to have signed in once: without an admin, nobody could put it back. Do it on the computer of the server, as the same user:

```sh
herdsman cloud backup --folder cloud --backup-key-file cloud-key/backup.key \
  --out cloud-2026-12-29-1200.backup
```

- **What is in it.** People, roles, projects, usage and settings, as of one moment. No sign-in is in it. The file is encrypted.
- **Make it often.** herdsman does not do that: let the system run the command, for example every hour, with a new name each time. What came after the last backup is lost with the disk.
- **Take it away.** A backup on the same disk is lost with the disk. Copy it to another computer, and look there whether new ones arrive.
- **Keep both keys** where your organisation keeps its passwords, and not beside the backups. Without the backup key nobody can read a backup. Without the receipt key nobody can use it.
- **Delete old ones,** for example after 30 days, when a newer one was tried. Whoever is purged at the Cloud is still in the older backups.
- **The disks need room.** While the command works, the data lies without encryption in a private folder for temporary files (`TMPDIR`). That disk needs room for twice the data and 128 MiB more. The disk of the new file needs room for the data and 128 MiB more. When both are one disk, the first amount is enough. The command removes the folder at the end.
- **One at a time.** Each backup looks for room only for itself. While one works, a second one of the same installation stops with an error, and the next one of the job makes up for it. Two installations that share a disk need times of their own for it, and so do a backup and a restore.
- **Try each one, and keep the last good one until then.** Only a restore shows that a backup and both keys are good: see [Try a backup](#try-a-backup).

### Put a backup back

1. **Stop the old server for good,** if there still is one, and the job that makes backups. Two servers of one Cloud would each take reports and orders, and nothing joins them again.
2. **Choose the admin who will repeat what is missing.** It has to be somebody who is an admin of the whole Cloud now, and who was one when the backup was made.
3. Make the new folder. Its disk needs room for twice the backup and 128 MiB more. If the command is killed, a hidden folder `.herdsman-cloud-restore-*` stays beside the new one, with the data without encryption. The next restore in the same place names such a folder, but does not remove it, because another restore can still work in it. Delete it only when it is from your own restore, and no restore uses it any more:

   ```sh
   herdsman cloud restore --from cloud-2026-12-29-1200.backup --folder cloud-new \
     --admin ada@example.com --backup-key-file cloud-key/backup.key --receipt-key-file cloud-key/receipt.key
   ```

   When it says that the clock is behind the last date in the backup, look at another clock. If the clock of this computer is wrong, set it right and try again. If it is right, the clock of the Cloud was once ahead. Then add the time that the other clock shows, with its zone: `--time 2026-12-31T10:05:00Z`. Do not let the same computer fill it in. After that, sign-ins and changes of rights work, but the Cloud takes no work in projects before the date that the command prints. An admin who was signed out everywhere while the clock was ahead cannot sign in. If you named that admin, make the restore again with another one: nobody else can sign in while the Cloud is closed.

4. **Name the new folder in both places:** in the service that runs `herdsman cloud serve`, and in the job that runs `herdsman cloud backup`. Each needs `--folder cloud-new` now, and keeps its other options. `--terminal-client-file` is one of them: a backup does not have the client's secret. A job with the old folder would go on without an error and save nothing that is new.
5. Start the server. **It has to say `IT IS CLOSED after a restore`.** If it does not, it runs on another folder: stop it. While the Cloud is closed, only this admin can sign in, at a terminal or with a browser. Everybody else is refused, and the computers keep their usage reports and send them later. A computer keeps at most 10,000 for each address, so do not leave the Cloud closed for days.
6. **Repeat what was changed after the backup.** The restore prints from when on. Write that date down, with what is still to do: a backup that is made while the Cloud is closed has a later date and misses the same. If the clock of the server was wrong when the backup was made, that date is wrong too. **After a restore with `--time`, never go by the dates that it prints.** In both cases, use a record from another clock of when this backup job started, or an earlier time that you know, and repeat what was changed since then. The name of the file and a log on the server can have the wrong time too. The file may have arrived elsewhere later. If you know only when it arrived, or nothing, compare the lists below with what you know before you open the Cloud. **Whoever was removed later is back,** and can sign in as soon as the Cloud is open. Whoever was purged later is back with their email and usage. Roles are as they were, and AI tools that were removed later are registered again. herdsman cannot see whether there was such a change, so the admin looks through `herdsman cloud people`, `herdsman cloud ai-tools` and each project.
7. Stop the server, open the Cloud, and start the server again. Then everybody can sign in, and has to do so again:

   ```sh
   herdsman cloud open --folder cloud-new --receipt-key-file cloud-key/receipt.key
   ```

8. **Make a backup of `cloud-new` and [try it](#try-a-backup).** Delete no older backup before that.

Never start a server on the old folder after that.

#### Try a backup

Do only step 3, with another new folder. When the command says that the installation is there, the backup and both keys are good. What it prints about the service and the job is not for a try: leave both as they are. Start no server on that folder, and delete it.

## When something goes wrong

| What you see | What to do |
| --- | --- |
| `nobody is signed in to a Cloud, or the sign-in has ended` | Sign in with `herdsman cloud login --url` and the address of your Cloud. |
| `the address of a Cloud is https://host, with a port if it needs one and nothing after it` | Leave out the path. `http://` works only on the same computer. |
| `the data in … is from an earlier herdsman, or empty` | A start converts the data for good. If you may want to go back, first make an export with the earlier version. Then run the command that the message names, and sign in again. |
| `the data is from a newer herdsman`, or `the data cannot be checked` | Read the reason. When the data is from a newer herdsman, install that version. |
| `the service file … is not the one that this herdsman … writes` | It can be your own file, or that of another version. `herdsman daemon install` replaces it. |
| `the service file … is not a regular file` | It is a link or a folder that somebody made, and `herdsman daemon install` refuses it too. Look at what it is, and move it away when you do not need it. |
| `systemd has herdsman-daemon.service with the state …, which is not the service that this herdsman writes` | Something else changes the service, such as a drop-in. Only a file of the system that sets timeouts for every service is fine. Look at the service with `systemctl --user cat herdsman-daemon.service`. If you want it so, run the command that the message names, and sign in again. |
| `somebody masked herdsman-daemon.service`, or the message above with `masked` | Run the `unmask` command that the message names, then sign in again. |
| `At the last check the service was inactive, but still enabled`, after `herdsman daemon stop` | It can start when you log in to the computer. Wait until every other command that starts the daemon has ended, such as `herdsman cloud login`. Then run `herdsman daemon stop` again. |
| `no daemon runs for the folder …` | `HERDSMAN_STATE_DIR` or `HERDSMAN_PRIVATE_HOME` is set. Unset it, or start that daemon yourself with `herdsman daemon run`. |
| `somebody else is signed in to … on this computer` | `herdsman cloud logout`, then sign in. |
| `the Cloud's admin has to look at the client's file on the server` | Tell whoever runs your Cloud. You cannot repair this. With the right file from them, `--client-file` works meanwhile. |
| `the provider did not take the client or its secret` | Google refused the client itself or its secret. The message does not say which. If you gave a file or a secret, it can be wrong or replaced: try once without `--client-file`, or ask for a new file. If you gave none, or that does not help, tell whoever runs your Cloud. They look at the client in Google's console. |
| `there is no connection to the Cloud`, or `the Cloud could not be asked, or something else answered in its place` | Look whether the address is right, the server runs and the proxy reaches it. |
| `there is no safe connection to the Cloud: its certificate is not good` | The proxy needs a certificate for this name that your computer trusts. |
| `the Cloud did not take the provider's proof` | After a restore, the Cloud is closed until an admin opens it: ask whoever runs it. An admin may have removed you, or ended your access less than a minute ago: try once more after two minutes. If that is not it, look at the clocks of both computers. |
| `it does not exist at the Cloud, or you may not do this` | The Cloud does not say which of the two. Ask an admin. |
| `the Cloud does not have this call, because its herdsman is older, or something else answered in its place` | Look at the proxy: it has to pass on every path. |
| `this Cloud cannot do that; its herdsman may be older` | Update herdsman on the server. |
| `it is not known whether the Cloud did it` | Run the line that is printed under it; see [When no answer came](#when-no-answer-came). |
| `the Cloud does not say yet that this is also kept outside its server` | This comes with every change, and the change is done. It says that there is no copy elsewhere; see [Limits](#limits). |

For whoever runs the server:

| What you see | What to do |
| --- | --- |
| `the receipt key: the file has to be a regular file and no link, belong to this user or to root, and be closed to everybody else` | `chmod 600` the file, and give its real path. |
| `the file is not the JSON file that Google's console gives for a client of the type Desktop app` | `--terminal-client-file` needs the file from [step 1](#1-make-a-client-at-google), as Google gave it. |
| `the file is of another client than the one for the terminals in the settings of the installation` | Download the file of the client whose id you gave to `init`. |
| People are told that `the Cloud's admin has to look at the client's file on the server` | Google does not take the secret in the file of `--terminal-client-file`. Download the file again, and start the server again. |
| `this folder has an installation of Herdsman Cloud already` | Nothing was changed. Start it with `serve`. |
| `the sealed data was changed or cut off, or the key is another one` | Try the backup key that belongs to this file. If it is the right one, the file is damaged: take another backup. |
| `the receipt key is not the one of this installation, or the receipts in the backup were changed` | Use the receipt key of the installation that the backup comes from. |
| `the clock of this computer is behind the last date in the backup` | See step 3 of [Put a backup back](#put-a-backup-back). |
| `work in projects is paused`, in the log of the server | Look at another clock. If the clock of the server is wrong, set it right and start the server again. If it is right, it was once ahead: nothing helps before the date in the log. See [Limits](#limits). |
| `WARNING: the last date in this backup is …` | The backup is good. Look at another clock: if the clock of the server is wrong, set it right and start the server again. If it is right, it was once ahead, and a restore needs `--time` while that date is more than a minute ahead. |
| `nobody with this email is an admin of the whole Cloud there` | Give `--admin` the email of somebody who was an admin when the backup was made. |
| `IT IS CLOSED after a restore` | See [Put a backup back](#put-a-backup-back), from step 5 on. |
| `nobody is an admin of the whole Cloud yet` | The first admin, whom you named at `init`, has to sign in once. Then make the backup. |
| `another backup of this installation still works` | Let it end. If this comes often, run the job less often. |
| `no room in` a folder | The message says how many bytes are missing. For a backup, `TMPDIR` can name a folder on another disk. |
| `the copy of the data is damaged`, from a backup | Keep the last good backup. The data of the installation itself has a fault. |
| `the copy took too long and was given up` | The disk is slow or busy. Try again when less is going on. |
| `the Cloud speaks plain HTTP, so it listens on a loopback address` | See [Put HTTPS in front of it](#6-put-https-in-front-of-it). |
| `another process uses this data folder`, or `a server or another command uses this installation; stop it first` | One server runs already. Stop it first. |

## Limits

- **A restore does not know what came after the backup.** You have to repeat removals by hand; see [Put a backup back](#put-a-backup-back).
- **A clock that was once ahead** leaves dates that have not come yet. Until the last of them, the Cloud takes no work in projects. The computers keep it for a while, and not all of it will count then. No command repairs this. The log of the server says `work in projects is paused`, with the date.
- **Nothing makes a backup by itself**, and nothing deletes old ones.
- **A list for people.** `herdsman cloud export` writes the projects, the repositories and which belong together into a file that you can read. No command reads it back, and it has no people and no usage in it. Stop the server first:

  ```sh
  herdsman cloud export --folder cloud --receipt-key-file cloud-key/receipt.key --out definitions.json
  ```

- **It was tried on Linux, but not with everything that you will use.** The automatic tests have a small proxy of their own and a pretended Google. Trials used the released previews of 1.0.0 for Linux on arm64, in containers:
  - **The Cloud, with rc.5:** a server and people on several machines signed in, sent usage reports, let an AI tool in, and put a backup back. Twenty people used it at once for four minutes. Google, the keychain, the AI tool and the source of the usage numbers were stand-ins, and no real browser was used.
  - **The daemon, with rc.5 and rc.6:** `herdsman cloud login` installed and started it with the real systemd of Ubuntu 24.04. No sign-in was completed there.
  - **Not tried in these:** the real Google, a ready-made proxy such as Caddy or nginx, a real browser, a real keychain on Linux, other distributions, x86-64, and use over days or weeks. So try your own setup with a few people first.
- **Only Google.** Other sign-in providers do not work with the Cloud.
- **One server.** Two processes cannot share an installation.
- **Tasks from other tools** are not in this version.

[Experimental surfaces](experimental.md) says what can change. The [threat model of the Cloud](cloud/threat-model.md) says what it defends against.
