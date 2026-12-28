# 0041: Usage is reported to each organisation by itself

Status: accepted

## Context

A person can work for more than one organisation, and an organisation can have several accounts and several addresses that want its reports. One list of accounts and one list of addresses for everything would send each organisation the numbers of the others, together with a sign-in token that is not meant for it.

## Decision

The settings have one entry for each organisation, `[usage.orgs.<name>]`. An entry has its own lists of addresses, accounts and tools, and its own sign-in provider. What is about the machine, such as the switch and the port, stays in `[usage]`.

Each organisation has its own person, its own item in the keychain and its own rules. Every address has its own queue, so one that cannot be reached holds back no other. A report goes to all addresses of its organisation, and so does the sign-in token: they have to trust each other as one organisation.

An account that one organisation lists is of no concern to the others. They get nothing about it, not even as somebody's personal use. An account has one owner: the settings are refused when two organisations list the same one. When an account goes to another organisation, what still waits about it is not sent to the one before.

Inside the daemon one object owns the sign-in of an organisation for as long as the daemon runs, whatever the settings become. What a sign-in brings counts only when the command that started it claims it.

## Consequences

`herdsman auth setup` runs once for each organisation, and changes the settings of that one alone.

A sign-in that ended, or that is for other settings than the present ones, stops new reports and keeps those that wait for the same person.

An address that is removed from an organisation loses its queue. The other addresses keep theirs.

An organisation that is removed from the settings gets nothing more, and its queues are deleted. They stay while there is no settings file, or while it cannot be read or is a link to nothing, because that says nothing about the organisation. Its sign-in stays on the machine until `herdsman auth logout --org <name>`.
