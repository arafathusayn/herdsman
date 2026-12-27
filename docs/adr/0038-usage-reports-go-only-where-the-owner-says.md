# 0038: Usage reports go only where the owner says

Status: accepted

## Context

An organisation that pays for coding tools wants to know who uses herdsman and how close people are to the limits of their subscriptions. Until now herdsman reported nothing at all. A setting that sends data somewhere is also a target: a repository that could switch it on, or change its address, would learn about everyone who clones it.

## Decision

herdsman sends nothing about its use unless the machine's owner configures an address for it, and never sends anything to its authors.

The settings are in a section of their own, `[usage]`, which is off unless set. It counts only in the user's own configuration file, or in a file outside every checkout that a person names with `-c` or `HERDSMAN_CONFIG`. A file inside a checkout cannot set any of its keys, even when a person names that file, and neither can a file found beside a repository, an entry of `[projects]`, a variable or a flag. The command stops and names the key. Unlike the values of [ADR 0036](0036-what-a-repository-s-own-file-may-choose.md), no approval allows it.

The section holds no secret. A key whose name contains `secret`, `password`, `token` or `key` is an error, and so is an address with a user name, a password or a query. The message names the key and never shows the value.

## Consequences

A user's own configuration file that is kept in a Git checkout, such as a folder of dotfiles, cannot hold `[usage]`; a separate file outside it, named with `HERDSMAN_CONFIG`, can. A person who reports usage has to be signed in for it, because the settings cannot carry a password.

A program that runs as the user can still edit the user's file.
