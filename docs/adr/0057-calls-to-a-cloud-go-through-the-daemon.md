# 0057: Calls to a Cloud go through the daemon in the Cloud's own contract

Status: accepted

## Context

The daemon alone has the session of a person at a Cloud, and no other program gets a token of it. Commands for people, projects and repositories still have to reach the Cloud. An admin also needs to know what became of an order such as ending somebody's access, even when its answer is lost.

## Decision

**The daemon serves the Cloud's own services.** On its socket it answers `PeopleService` and `ProjectService` of `herdsman.cloud.v1beta1` and sends each call on as whoever is signed in at that moment. `cloudlink.Ask` is the one way out: it takes the service and a method of it, and offers neither the client nor the sign-in. Another service of the contract needs a field in `cloudlink.Services`, a line for each call in the daemon, and a field in `client.Cloud`.

**An answer belongs to the sign-in that asked.** When the person signs out while a call runs, the call stops, and its answer goes to nobody. It is not sent again, because somebody else can be signed in by then. For an order, the command then says that the end is not known.

**A command belongs to one sign-in.** Each answer of the daemon has a name of its sign-in in the header `Herdsman-Cloud-Sign-In`, and the client in `sdk/client` repeats the first one in every later call. When another sign-in counts by then, the daemon refuses and sends nothing, so an order never goes out as somebody other than the person who looked up whom it is about. A change without a name is refused too. The name is made from the random id in the daemon's note, which itself stays inside, because it is a part of the name of an item in the keychain. It is in a header because the messages are the Cloud's, and no command has to think of it. `WhoAmI` of the sign-in takes and gives it too, so an order begins with this one call.

**The Cloud decides on rights.** The daemon passes on what it is asked and checks no role. It refuses browsers, and it refuses everything when it only reads, as for the sign-in. Agents get no tool for these calls.

**Codes go through, words do not.** The daemon keeps the code of the Cloud's error and the time to wait. The text is ours, because a Cloud or a proxy could write anything into theirs.

**One id for one order.** The command makes the operation id before it sends an order and uses it for every try, and the Cloud does an order once. When no answer comes, the command says that the end is not known and prints the line that sends the same order again.

**Once in doubt, always in doubt.** An order can take away the right to give it. When its answer is lost, the next try is refused, and that refusal says nothing about the first. The client in `sdk/cloud` tries again by itself, so it alone knows this: it puts `ErrMayBeDone` into the error once one try can have arrived. The daemon then gives the error of an order no code of the Cloud, which by the contract means that nobody knows. The command does the same for its own tries, and only a success ends the doubt. An answer without the parts that it has to have is no success. A 404 is no refusal by itself: a proxy that waited too long for the Cloud can give such a page. Only an error in the form of the protocol says that a Cloud does not have the call.

**An order is given again by whoever began it.** The Cloud knows an operation id only together with a person and a computer, so for another person the same line would be a new order. The printed line has a second part, which the daemon makes from the Cloud's address, the person's id and the random id of the computer. The command compares it before it sends anything. An id that a script made up itself has no such part and is not compared: it is for the person, the computer and the Cloud of now. The JSON has the whole value too, so a script can be as safe as a person.

**A success is what the Cloud recorded.** Every success can be the answer to an earlier try, also when the client alone tried again, and somebody can have changed it since. So the text for each order says what the Cloud wrote down, and none says how it is now. The Cloud also takes some orders that have nothing to change, such as the dismissal of somebody who is no admin. For these the text names the order alone, and claims no change.

**An id is what the Cloud says it is, and a name can be the same.** When a word fits the name of one project and the id of another, the command refuses. `id:<id>` means the id alone, and the printed lines use it. An id has a fixed form, which the client checks in every answer, and what is neither an address nor an id leaves no command.

**A question for what a person cannot undo.** `purge` asks at the terminal and shows whom it is about. `remove` and `dismiss-admin` ask when a person means themselves, because then only another admin can undo them. Whether it is themselves goes by the person's id at the Cloud, which stays when the email changes. `--yes` answers for a script. Ending somebody's access asks nothing: it is for a hurry, and the person can sign in again. The commands for projects ask nothing either: whoever may give one of these orders may also give its opposite. Only a project cannot be deleted again, and an empty one does no harm.

**The computer spells the address of a repository.** `client.CloudRepository` makes the one spelling before the address goes to the daemon, so a password in a URL gets no further than the command.

## What lost

- **A service of the daemon with its own messages for people.** Every call of the Cloud would exist twice, with a translation between the two.
- **One call with a method's name and bytes.** It would pass on calls that nobody thought of, those of the sign-in too.
- **A token for the command.** A second owner of a session uses up the tokens of the first.
- **Keeping unfinished orders in a file.** The command would then repeat an order on its own, long after the admin gave it.

## Consequences

Every program that runs as the person can use the rights that the person has at the Cloud, as with `herdsman cloud logout`. The Cloud's audit names the person and the computer.

An email is looked up in the list that the Cloud shows the caller. In a large organisation that takes several calls.
