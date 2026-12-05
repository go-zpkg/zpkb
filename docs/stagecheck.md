# zpkb stagecheck: refusal codes

`zpkb stagecheck` stages the build environment of a seed pass into a scratch
rootfs exactly as `zpkb builder` does (closure, loader, stubs, soname census,
and with `--pass1-ledger-sha256` the seed glibc), runs every post-staging check,
**builds nothing**, and removes the scratch tree. It takes the flags of
`zpkb builder`; `--require-sonames` is on unless you pass `=false`.

```
zpkb stagecheck --dist "$ZPKG_DIST" --platform linux/x86_64 --pass1-ledger-sha256 sha256:<hex>
```

Exit status: `0` the rootfs would be accepted, `1` refused, `2` usage.

Every refusal is one line per offender, at the start of the line:

```
<CODE> file=<what offends> expected=<what the rule wanted> rule="<the rule>" [detail=<sentence>]
```

`zpkb builder` prints the same lines (one implementation), so a pass that
skipped the check still says why it stopped. The codes are stable: a code is
never reused for another rule, and a test asserts that the codes the program
can print and the sections of this page are the same set, in both directions.

A seed pass costs hours of runner time. Each code below was a failure that was
paid for once and is now decided from the staged tree alone.

## STAGE-CLOSURE-UNRESOLVED

**Refused:** a toolchain root (or one of its dependencies) has no published
artifact for the target platform, or two roots demand versions that do not intersect.

**Why:** nothing can be staged; the later steps would all fail on a missing tree.

**Fix:** publish the artifact for that platform (`zpkb builder --dry-run
--platform <p>` names every blocked root), or drop the root from `--toolchain`.

**Example:**

```
STAGE-CLOSURE-UNRESOLVED file="toolchain roots for linux/s390x" expected="a published artifact per root and per dependency" rule="every toolchain root must resolve to a published artifact for the target platform" detail=...
```

## STAGE-INSTALL-FAILED

**Refused:** an artifact of the closure could not be fetched or unpacked completely.

**Why:** a half-written prefix is taken as "already present" by later runs, and
a package with a loader or library missing starts a build that dies at exit 127.

**Fix:** read `detail`; remove the named prefix if a previous run left it
half-written, then re-run.

**Example:**

```
STAGE-INSTALL-FAILED file=/tmp/rootfs/zpkg/gnu.org/glibc/v2.44.0 expected="a complete unpacked artifact" rule="every artifact of the closure must unpack completely into the store" detail=unpack: unexpected EOF
```

## STAGE-LOADER-NAME-UNKNOWN

**Refused:** `artifact.LoaderNameFor(<arch>)` has no entry for the target architecture.

**Why:** the loader's file name is not derivable from other architectures
(s390x is `ld64.so.1`, not `ld-linux-s390x.so.1`), so the loader cannot be found or posed.

**Fix:** read the name off a published glibc for that architecture and add it to
`go-zpkg/artifact` (`LoaderNameFor`).

**Example:**

```
STAGE-LOADER-NAME-UNKNOWN file=artifact.LoaderNameFor(ppc64le) expected="a loader file name" rule="the target architecture must have a known dynamic-loader name" detail=...
```

## STAGE-LOADER-ABSENT

**Refused:** the staged `gnu.org/glibc` does not contain the architecture's dynamic loader.

**Why:** every artifact ELF names the loader as PT_INTERP; without it nothing in
the rootfs starts and the shell prints "required file not found". `detail`
lists what the glibc directories do contain, because "not found" is a fact about
the lookup (`lib/glibc-*/`, `lib/`, `lib64/`) as much as about the tree.

**Fix:** make sure `gnu.org/glibc` is in the toolchain and that its artifact
puts the loader in one of the searched directories (go-zpkg/artifact
`FindLoaderFor`). Seed pass 2z hit this on 2026-12-04 before artifact v0.104.0.

**Example:**

```
STAGE-LOADER-ABSENT file=/tmp/rootfs/zpkg/gnu.org/glibc expected=ld-linux-x86-64.so.2 rule="the staged gnu.org/glibc must contain the architecture's dynamic loader" detail=no x86-64 loader (ld-linux-x86-64.so.2) in the staged glibc ...
```

## STAGE-STUB-TARGET-ABSENT

**Refused:** a stub in `/usr/bin` execs a file that does not exist in the rootfs.

**Why:** the tool exits 127 when a build first calls it, far from the cause.

**Fix:** the closure installed a stub without its file: stage the package that
provides `expected`, or fix the stager.

**Example:**

```
STAGE-STUB-TARGET-ABSENT file=/usr/bin/gzip expected=/zpkg/gnu.org/gzip/v1.14-hx/bin/gzip rule="a /usr/bin stub must exec a file that exists in the rootfs" detail=-> /zpkg/gnu.org/gzip/v1.14-hx/bin/gzip: the target is absent from the rootfs
```

## STAGE-INTERP-ABSENT

**Refused:** a stub's target is an ELF whose PT_INTERP loader is not in the rootfs.

**Why:** the shell reports a file whose loader is missing as "required file not
found", which looks exactly like an absent file. Seed pass 2z2 (2026-12-04)
staged 257 stubs of which 193 named the seed glibc's loader and the seed glibc
was not staged: one line per stub says so before any build runs.

**Fix:** stage the glibc that carries that loader. For a pass that consumes a
seed pass, pass `--pass1-ledger-sha256` so the exact seed glibc is staged
(the audit then runs after it); otherwise fix the artifact's PT_INTERP.

**Example:**

```
STAGE-INTERP-ABSENT file=/usr/bin/cat expected=/zpkg/gnu.org/glibc/v2.44.0-huygmob6pipxqlppx/lib/glibc-2.44/ld-linux-x86-64.so.2 rule="an ELF a stub execs must have its PT_INTERP loader present in the rootfs" detail=-> /zpkg/gnu.org/coreutils/v9.12-h42yajw6ur2qkbaer/bin/cat: its loader ... is absent from the rootfs
```

## STAGE-SONAME-UNRESOLVED

**Refused:** a staged ELF has a DT_NEEDED soname that does not resolve on the
loader path of that binary (its RPATH/RUNPATH, `$ORIGIN` expanded, the dependency
closure's library directories, the libc directories).

**Why:** a tool that wants it exits 127 when a build first runs it. The census
asks the loader's question per binary, not "does the file exist somewhere".

**Fix:** close the closure (add the package that provides `expected` as a
dependency), or stage the library. Seed pass 1g: `libpcre2-8.so.0` for grep.

**Example:**

```
STAGE-SONAME-UNRESOLVED file=/tmp/rootfs/zpkg/gnu.org/grep/v3.12.0/bin/grep expected=libpcre2-8.so.0 rule="every DT_NEEDED soname must resolve on the loader path of the binary that needs it"
```

## STAGE-SEED-GLIBC-UNSTAGED

**Refused:** with `--pass1-ledger-sha256`, the exact seed glibc that pass's
signed provenance names could not be staged: no glibc in the closure, no
registry, no provenance that vouches for the closure's glibc, zero or several
candidate seed glibcs, bytes other than the ones the provenance names, or a
prefix that was skipped.

**Why:** the first pass's binaries carry the seed glibc's loader as PT_INTERP;
without it none of them starts (see STAGE-INTERP-ABSENT).

**Fix:** read `detail`: it names which of those steps failed. Check that
`$ZPKG_DIST` leads to a registry holding the pass-1 outputs and that the ledger
digest is the pass that built them.

**Example:**

```
STAGE-SEED-GLIBC-UNSTAGED file=/tmp/rootfs/zpkg/gnu.org/glibc expected="the seed glibc named by pass-1 ledger sha256:<hex>" rule="a rootfs built from a seed pass must hold the exact seed glibc that pass's provenance names" detail=seed glibc: ...
```

## STAGE-SEED-REFERENCE

**Refused:** (emitted by `zpkb factory`, on a build's output, not by stagecheck's
staging) an output names a seed prefix in PT_INTERP, RUNPATH, RPATH, a symlink
target or its text.

**Why:** such an output runs only where the seed is installed, so it must never
be published.

**Fix:** build the output against the closure's glibc, not the seed's; a seeded
pass (`--seed-ledger`) is not gated, and its outputs are never promotable.

**Example:**

```
STAGE-SEED-REFERENCE file=bin/tool expected="no path under the seed prefix /zpkg/gnu.org/glibc/v2.44.0-hseed" rule="an output must not name a seed prefix in PT_INTERP, RUNPATH, RPATH, a symlink or its text" detail=PT_INTERP /zpkg/gnu.org/glibc/v2.44.0-hseed/lib/ld.so is under the seed prefix /zpkg/gnu.org/glibc/v2.44.0-hseed
```

## STAGE-ORIGIN-UNVERIFIED

**Refused:** in a seed-pass rootfs (`--pass1-ledger-sha256`), an installed
artifact carries no verified seed claim, or its installed bytes are not the bytes
of the signed artifact. `zpkb stagecheck` runs `zpkb origin --seeded --root
<out>/zpkg` after staging and prints one line per offender, taken from origin's own
message (seed pass 2z3: "43 of 43 artifacts are not verifiably seed-built").

**Why:** the directory name is a claim the installer made, the signature is about
a tarball. Pass 2 may only stand on artifacts a pass-1 signature vouches for, byte
for byte; anything else is a rootfs nobody can account for.

**Fix:** read the `detail=`: a missing or unsigned claim means the artifact was not
built by the seed pass (rebuild it or drop it from the toolchain); a "now serves
digest" or "differs from the artifact's" means the registry or the install moved
since the claim was signed (reinstall). `--seed-ledger-sha256 <hex>` makes the
check require that exact ledger; without it any verified seed claim is accepted.
Needs the registry (`--dist`).

**Example:**

```
STAGE-ORIGIN-UNVERIFIED file=zpkg expected="a verified seed claim for every installed artifact" rule="every artifact installed in a seed-pass rootfs must carry a verified seed claim and its installed bytes must be the signed artifact's" detail=gnu.org/glibc v2.44.0 (linux/x86-64): no signed seed claim
```
