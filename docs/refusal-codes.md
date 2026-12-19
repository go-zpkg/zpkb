# Refusal codes

A refusal that a script or an operator has to recognise carries a stable code at
the start of its message, so the text can be reworded without breaking a match.
A code is never reused for another condition.

## FACTORY-AMBIENT-MISSING

`zpkb factory` exits 2, before building anything, when a **seed run** under
`--libc=zpkx` on linux names a recipe list that lacks a project the build
wrapper puts into every build's environment.

Those projects are `buildscript.ZpkxAmbientProjects()`, one definition read by
the wrapper, the scheduler's ordering edges and this gate: `gnu.org/glibc`,
`kernel.org/linux-headers`, `gnu.org/binutils` and `libcxx.llvm.org`.

A run is a seed run when it has `--seed-ledger` or `--bootstrap`, or when the
operator passes `--require-ambient`. A mirror (`--mirror-from`) and a
`--test-only` run build nothing and are never refused. A project already in the
stage plan (an earlier chunk of the same stage) counts as present.

Why: seed pass 1z (2026-12-04) built 26 recipes without `libcxx.llvm.org`. The
wrapper took libc++, libc++abi and libunwind from the bootstrap dist, every C++
product linked them, pass 1 neither rebuilt nor published them and no product
declared them, and pass 2 stopped on `no libcxx.llvm.org for linux/x86-64`
hours into the run.

Fix: add the named project(s) to the recipe list, in order after `llvm.org`.

## SOURCE-VERSION-ABSENT

A build fails with this code, naming `project@version`, when every source URL
of its recipe answered 404 or 410 for the version it was building.

Why: an exact pin (`--versions "=X"`, or a lock) is planned with no network,
because the lock's sha256 stands for the version's existence and pass 2 runs
without a network. A pin of a version that does not exist upstream therefore
passes the plan and is first refused here, at the fetch. Other fetch failures
(5xx, transport, checksum) keep their own messages.

Fix: correct the pin or the lock; the version named does not exist upstream.

## PASS2-PIN-WITHOUT-TAG

`zpkb factory --offline` exits 2, before building anything, when an exact pin
(`project@=X`, or a `--lock` pin) has no upstream tag recorded in the lock for
that version. The message names the project and the version.

A registry-only run does not list an upstream, so it cannot learn which tag a
pinned version came from, and the tag is what a download URL
(`{{version.tag}}`) needs. It never falls back to the network: that would turn
an offline run into one that works until a host is unreachable. An exact pin
whose lock entry carries a tag skips the upstream listing entirely.

Fix: regenerate the lock with `zpkb lock`, which records `tag = "..."` for each
pin it resolved from the recipe, or drop `--offline`. A lock written before the
tag field existed has no tags.

## OFFLINE-UNPINNED

`zpkb factory --offline` exits 2, before any network call, when the run would
have to resolve a project that has no exact pin. That covers a requested project
and a closure dependency alike (a dependency is resolved with `*` unless pinned).
The message names the first such project, in run order. A mirror run
(`--mirror-from`) resolves nothing and is not checked.

Fix: pin the project (`project@=X`, or a `--lock` pin, with its tag), add it to
the lock with `zpkb lock`, or drop `--offline`.

## OFFLINE-SOURCE-MISSING

`zpkb factory --offline --source-dir DIR` never downloads. It exits 2, before
any build, when a pinned source's digest (from the lock's `.sources` sidecar)
has no `DIR/sha256/<hex>` file. The message names the project and the digest.
The recipe is read too: a git candidate (never cloned offline), an archive the
lock lacks, or a mirror group with no archive in the lock is refused the same
way, and an offline build does not fetch a `sha:` checksum file (the lock
verified it when it was written).

Fix: run `zpkb sources --lock <lock> --out DIR` with network access, or drop
`--offline`. Note for builders: `go-zpkg/packages` `builder/sovereign-build.sh`
must keep `SOURCE_DIR` like `OFFLINE` and run `zpkb sources` on the host.

## SOURCES-VERSION-UNCOVERED

Two or more `sources` entries share a destination (the cleaned `dest`, plus the
file name for `extract: false`), all of them carry a `versions` constraint, and
none holds for the version being built. They are alternatives, so one must. The
build is refused, naming the destination and the version, and nothing is
fetched. A restricted entry alone on its destination is optional and never
raises this; an unrestricted entry on the destination makes it an overlay.
Fix: add an entry whose `versions` covers this version.

## SOURCES-AMBIGUOUS

Two or more `sources` entries, all version-restricted, land on the same
destination (the cleaned `dest`, plus the file name for `extract: false`) and
more than one holds for the version being built. Which one wins would be an
accident, so the build is refused naming two of the URLs. Fix: make the
`versions` constraints disjoint. An unrestricted entry beside a restricted one
on the same `dest` is NOT this refusal: archives overlay on a directory, as two
unrestricted ones do today.

## SOURCES-VERSIONS-INVALID

A `sources` entry's `versions` is not a string, or is a string that is not a
constraint of the dependency grammar (`^2.12`, `>=2.12<3`, `=2.11.4`, `*`,
alternatives joined by `||`). It is refused when the recipe is loaded, because
the evaluator is lenient and would otherwise read a typo as a constraint that
selects nothing or everything. Fix: write a constraint of that grammar.

## SOURCE-DIGEST-MISMATCH

`zpkb sources` exits 1 on bytes whose `sha256` is not the digest the lock
records, whether they came from the mirror or from upstream, and stores
nothing. The factory refuses a store file that does not hash to its name the
same way. The
message names the project, the expected and the computed digest.

Fix: check that the mirror and upstream still serve the pinned release, or
re-pin the source and regenerate the lock.

## SOURCE-LOCK-STALE

The `.sources` sidecar (format `zpkb-sources 2`) names, in its mandatory `lock`
line, the sha256 of the lock file it was written for. `zpkb sources` and
`zpkb factory --source-dir` exit 2 when the lock's bytes no longer hash to it,
or when the line is missing: the digests may describe other pins.

Fix: regenerate both with `zpkb lock -sources -o <lock>`. A lock written
without `-sources` removes the old sidecar.

## GNU-SIG-UNVERIFIED

`zpkb lock -sources` could only read an unpinned GNU source from a mirror
(ftp.gnu.org did not answer), and the source's GNU detached signature could not
be verified, so the digest is NOT recorded and the lock is not written. The
message says why: no `.sig` on the mirror (or one over 8 KiB), an unreadable
signature, a keyring that is not the one pinned in code, a signature made by a
key that is not the package's declared signer (or a signing subkey of it), a
declared signer absent from the committed GNU keyring (`fetch/gnu-keyring.gpg`),
a signer or signature the policy refuses (a key or subkey not yet valid, or
already lapsed, at the instant the signature says it was made; any revocation
of the key, a subkey or its user ID, whatever its date; RSA under 2048 bits,
DSA, a SHA-1 or MD5 digest, a signature dated in the future, a signature whose
own lifetime has ended), a source larger than 1 GiB, or a signature that does
not verify over the bytes received.

Expiry of the KEY is judged at the signature's instant (user decision
2026-12-19): a key that lapsed after it signed still vouches for the bytes.
Everything else is judged now: the signature's own lifetime and its date in the
future. Limits, stated rather than hidden: a key stolen after it lapsed can
date a signature inside its validity, until the keyring carries a revocation or
the pin is removed; a signing subkey that signed and then lapsed is refused
once the primary key was refreshed (it fails closed; the cause is the key, not
the mirror, and a retry does not change it); one revoked user ID beside a sound
one does not refuse the key (current behaviour, under review).

A mirror that answers with such a refusal is not skipped for the next one. A
plain build never takes this path: it refuses an unpinned GNU URL before asking
any mirror. `zpkb sources` never reaches this discovery for a pinned source, and
its lock now always declares the digest it holds the bytes to, so the same
refusals apply only to `zpkb lock -sources`. `zpkb lock -sources` lists every
refusal of the pass, then fails.

Fix: run `zpkb lock -sources` from a host that reaches ftp.gnu.org, or pin the
sha256 in the recipe.

## GNU-SIGNER-UNPINNED

`zpkb lock -sources` would have to discover the digest of an unpinned GNU source
through a mirror, but no signer is declared for that package, so nothing says
whose signature to trust. (`zpkb sources` refuses an invalid digest before any
download, so it does not answer this code now that the lock declares its
digests.) Corner case: if two recipes share a GNU URL, the first unpinned and
the second pinned, and ftp.gnu.org is down, the unpinned one is refused with
this code. It fails closed. The signer is chosen by us in
`fetch/gnu-signers.go` (a table from the package directory under
`https://ftp.gnu.org/gnu/` to full 40-hex primary-key fingerprints), never by
the signature a mirror serves. A source whose recipe pins its `sha256` is never
refused with this code: the pin is declared before the download and the mirror's
bytes are held to it (zpkb v0.157.0 and earlier did not declare it when locking,
and refused pinned sources too).

Fix: add the package with the fingerprint taken from the maintainer's release
announcement (quote its URL in the comment and the PR), or pin the sha256 in
the recipe.

## LOCK-OVERRIDES-MISMATCH

`zpkb lock --check` exits 2, before it re-resolves anything, when the lock's
`overrides` header differs from the overrides the check was given
(`--overrides` / `OVERRIDES`). The header is `sha256:<hex>` over the logical
overrides of every project the lock's roots read (the sets expanded and the
whole closure, unresolved projects included, not only the pinned ones; project
names and parsed operations; overrides of other projects, comments, layout and
`why` texts do not enter; independent of file order, path and mtime), or `none`
for a lock written without overrides, or with none touching a project it read.
The check rebuilds that project set from the lock's roots. The message names
both values.

Fix: pass the same `--overrides` directory the lock was written with, or omit it
for a lock that says `none`; or regenerate the lock with `zpkb lock`. A lock
without an `overrides` header predates the field and is not judged against its
overrides (a mistyped `--overrides` directory is still refused, see below).

## LOCK-OVERRIDES-DIR

`zpkb lock` and `zpkb lock --check` exit 2 when `--overrides` (or `OVERRIDES`)
names a path that cannot be read or is not a directory. A mistyped path would
otherwise read as "no overrides". An empty value still means none. This holds
for every lock checked, including one without an `overrides` header: that is
the one thing a legacy lock is refused for.

Fix: correct the path, or omit `--overrides`.

## LOCK-OVERRIDES-MALFORMED

`zpkb lock --check` exits 2 when the lock has an `overrides` header that is
empty or not a string. Treating it as absent would switch the check off for a
lock that claims it was written with overrides.

Fix: regenerate the lock with `zpkb lock`, or delete the header line if the lock
predates the field.

## LOCK-OVERRIDES-ANCHOR

`zpkb lock` exits 2 and writes nothing when the lock it rendered has no
`pinned` line to place the `overrides` header before. The lock layout is owned
by go-zpkg/artifact; an unexpected shape is refused, never patched silently.

Fix: update zpkb and artifact to matching versions, and report the layout
change if both are current.

## OVERRIDES-SYMLINK

`overrides.Apply` returns an error, before writing or resetting anything, when
any component below `Root` of a path an override patch touches is a symbolic
link (a linked project directory or a linked `package.yml`). The message names
the link. `os.WriteFile` follows links, so an absolute link such as
`projects/acme.org -> /elsewhere/acme.org` would carry the write into another
tree, check mode included.

Why: go-zpkg/packages `logicalise` copies the pantry with `cp -R` (links kept)
and applies the overrides to the copy; an absolute link made it write into the
original pantry (go-zpkg/packages#597).

Fix: replace the link with a real directory or file in the tree, or copy the
pantry with links dereferenced or dropped.

## OVERRIDES-PATH-ESCAPE

`overrides.Apply` returns an error, before writing or resetting anything, when a
path an override patch touches is absolute or, once cleaned, climbs out of
`Root` with a `..` component (`../x`, `projects/../../x`). The message quotes the
path. An override is a diff against the pantry root; a path that leaves it would
write into another tree.

Fix: correct the patch so every path is relative and stays below the pantry root.

## LOCK-TAG-MISMATCH

`zpkb factory` refuses a pin whose lock tag does not derive to the pinned
version under the recipe's own `versions:` rules: the tag with each `strip:`
pattern removed, a dashed CalVer rewritten to dotted form and a leading `v`
dropped must equal the version. A recipe with several `versions:` blocks is
judged the way the resolver judges it: the `strip:` rules of every block apply.
The message names the project, the version and the tag.

Every exact pin of the run is checked up front, before anything builds: the run
exits 2 with this code. A mismatch that still surfaces later, from a recipe's
plan, exits 1 at the end of the run (as does `PASS2-PIN-WITHOUT-TAG`), so a
bootstrap pass never goes green on a wrong pin.

The lock's spec hash covers the recipe and the version but not the tag, so a
tag edited by hand, or left over from another version, would otherwise be
fetched for whatever version the lock names. A recipe that lists GitHub release
display names (`github: owner/repo/releases`) has no tag derivable from the
version offline and is not checked.

The up-front check refuses two further cases with the same code and exit 2:

- a project that this platform would skip is still judged, because a wrong tag
  is a wrong lock whichever platform builds it; and
- a recipe whose `strip:` rule does not compile as a pattern, the message
  saying "reading the recipe's strip rules".

A lock pin with no tag (an older lock) or recorded for another version than the
run's exact pin is not judged here: the first is `PASS2-PIN-WITHOUT-TAG`'s
business on a registry-only run, the second is left to the plan.

Fix: regenerate the lock, or correct the tag.

## BUILD-NEEDED-UNDECLARED

After a build, `zpkb factory` reads every ELF a loader can reach under the
install prefix, that is an ELF with an execute bit set (wherever it is) or any
ELF under a `lib` or `lib64` directory (`neededAuditReaches`) or the in-prefix
regular target of a symlink or hard link under one, and
reports a `DT_NEEDED` soname that none of these provides: the artifact itself,
the C library and its implicit roots (`artifact.ImplicitSonameProject`, plus the
vdso and musl names), or a project in the recipe's declared runtime dependencies
**or their transitive runtime closure**. "Provides" means a regular file, or a
symlink that resolves inside the same prefix, that is an ELF shared object under
a `lib` or `lib64` directory. A dangling symlink, a symlink leaving the prefix, a
file that is not an ELF and a file under `share/doc` provide nothing.

A non-executable ELF outside the lib dirs is data (for example the fixtures of
`src/debug/elf/testdata/` in a language's source tree, which refused go.dev
1.27.5) and is not audited. The hole this leaves: a mode-0644 plugin that a
program dlopens from outside `lib/` is not audited either; make it executable or
install it under `lib/`. The publish-side runtime-dependency announcement
(`runtimeDepsFromTarball`) applies the same predicate from the tar header, so a
data fixture neither adds a dependency nor can fail publish.

Both sides build one entry list (name, mode, type, link as written: from
Lstat/Readlink on the install tree, from the tar headers at publish) and give it
to one function, `reachableFiles`, which follows a link under a lib dir through
any number of relative hops (at most 40; a loop or a longer chain reaches
nothing) and counts each resolved file once, so a soname link and its target are
one file against the cap. Named gaps, identical on both sides: an absolute link
target is not followed (publish does not know the install prefix, and an
artifact linking into its build prefix is not relocatable); a path through a
symlinked directory is not followed; a mode-0644 plugin outside `lib/`.

It is a report by default and fails the project at stage `needed-audit` with
`--require-declared-needed`; a seed run is always fatal. The message names the
soname, the ELF, the project that provides it and the fix.

Fix: declare the provider under `dependencies:`, or disable the auto-detection
that linked it. See [needed-audit.md](needed-audit.md).

## BUILD-NEEDED-UNREADABLE

The same audit could not read part of the artifact: an unreadable file, a file
with the ELF magic that does not parse, a dynamic ELF whose dynamic segment
cannot be read (including one without section headers that has no usable
`PT_DYNAMIC`), a prefix that cannot be walked, or a bound exceeded. It is never
a silent skip: a file the audit cannot read is not a file with no `NEEDED`.

Fix: repair or strip the offending file, or split the tree under the bounds
listed in [needed-audit.md](needed-audit.md).

## PUBLISH-RUNTIMEDEPS-UNWRITABLE

`zpkb publish` could not write the artifact's runtime-dependencies annotation
(`io.github.go-zpkg.runtime.dependencies`, go-zpkg/zpkb#619): the tarball could
not be read, an ELF in it did not parse (the build audit refuses the same file
as `BUILD-NEEDED-UNREADABLE`), a bound was exceeded, or artifact's
`FormatRuntimeDeps` refused the names. The publish stops, nothing is pushed: an
artifact whose declaration cannot be written would reach consumers undeclared.

The annotation names the toolchain-runtime projects (`runtimeDepsOf`) that an
ELF in the artifact NEEDs AND that were in this build's toolchain environment:
glibc and libcxx.llvm.org when the build had them, and the libstdc++/libgcc
fallback (`gnu.org/gcc/libstdcxx`, `gnu.org/gcc`) when libcxx was not staged.
The build audit uses the same function, so a soname it would not announce is
`BUILD-NEEDED-UNDECLARED` there.

Fix: repair the artifact's ELF, or declare the provider under `dependencies:`.
