# NEEDED audit (`zpkb factory`)

After a build, `zpkb factory` reads every ELF file under the install prefix and
checks each `DT_NEEDED` soname. A soname is accepted when it is provided by:

1. the artifact itself (a file of that name under its own prefix);
2. the C library (`libc.so.6`, `libm`, `libdl`, `libpthread`, `librt`, `libutil`,
   `libresolv`, `libnsl`, `libcrypt`, `libanl`, `libthread_db`, `libBrokenLocale`,
   `libmvec`, `libnss_*`, the loader, the vdso, and musl's `libc.musl-*` /
   `ld-musl-*`);
3. a project in the recipe's **declared runtime dependencies** for the target
   (`dependencies:` as `build.EvalLinkDepsAt` evaluates it), looked up in the
   resolved prefixes of the build.

Why: a consumer's install resolves its closure from the recipe's `dependencies`
(not from the build's identity record, which is fixed before the build runs). A
library linked in from somewhere the recipe does not declare is therefore not
brought along, and the binary fails to start (go-zpkg/zpkb#164).

## Modes

| flag | effect |
|---|---|
| (none) | findings are printed to stderr, the build continues |
| `--require-declared-needed` (`$REQUIRE_DECLARED_NEEDED`) | any finding fails the project at stage `needed-audit` |

A seed run (`--seed-ledger`) is always fatal: its outputs become the next
pass's toolchain closure, and `builder --require-sonames` refuses a closure
with an unprovided soname. (Seed pass 1, 2026-12-13: gettext, ncurses and
llvm.org NEEDed `libc++.so.1` through the wrapper's ambient `libcxx.llvm.org`,
which no recipe declares; pass 2 stopped before compiling anything.)

Report first, fatal on request: the same two steps as `zpkb builder
--require-sonames`. A fleet that was never audited cannot be turned red in one
commit; turn the flag on per lane once its report is empty.

## Codes

| code | meaning |
|---|---|
| `BUILD-NEEDED-UNDECLARED` | an ELF NEEDS a soname that is not the artifact's, the libc's or a declared dependency's. The line names the soname, the ELF (relative path), the project that provides it (a resolved build dependency, else a store search) and the fix. |
| `BUILD-NEEDED-UNREADABLE` | the audit could not read part of the artifact: an unreadable file, a file with the ELF magic that does not parse, a declared dependency prefix that cannot be walked, or a bound exceeded. Never a silent skip. |

Fix an `UNDECLARED` finding by declaring the provider under `dependencies:`, or
by disabling the auto-detection that linked it (a configure flag such as
`--without-<lib>`, or a wrapper that pulls a library from the bootstrap dist).

## Bounds

A tree past a bound is refused with `BUILD-NEEDED-UNREADABLE`, not half-read:

- 200,000 entries per walked prefix;
- 1,000,000 regular files in the artifact;
- 20,000 ELF files inspected;
- 1 GiB per ELF;
- 1,000,000 entries walked in the store to name a provider.

## Limit

Rule 3 reads the declared projects' **own** files. A soname that a declared
project only depends on in turn is not seen, so a direct link against it is
reported; declare it (a direct NEEDED is a direct dependency). This is why the
default is a report.
