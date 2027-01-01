# Calltrail

Builds a call graph from source code without running it. One program, one
language file per language, and one rules file per project for corrections.

Languages included: Python, JavaScript/TypeScript, Java, Go, C/C++.

## Use

`dist/<system>/` holds the program and, next to it, the `languages` folder. Copy
both. On macOS or Linux:

```sh
calltrail scan path/to/project -o graph.json      # write the graph
calltrail callers Client.query -graph graph.json  # who calls it
calltrail callees main -depth 0 -graph graph.json # everything it reaches
calltrail path main Client.query -graph graph.json
```

Without `-graph`, a query scans the project first. `calltrail help` lists all
options. Answers are JSON on standard output; the summary goes to standard error.

## What a graph contains

| Part | Content |
|---|---|
| `functions` | Every function that is called or calls, with file and lines. `path#Class.method` is its id |
| `calls` | Every call site: where it is, `status`, and its `targets` |
| `entries` | Where code starts to run because of something outside it: routes, pages, events in HTML templates |
| `rules` | Which corrections were used, and which matched nothing |
| `problems` | Files that were skipped or could not be read completely |

A call is `resolved` (reaches the project's code), `external` (a library) or
`unresolved`, with the reason in `why`. Each target has a confidence:

| Confidence | Meaning |
|---|---|
| `rule` | Your rules file says so |
| `certain` | The name can mean only this function |
| `likely` | Following values and types gives only this function |
| `possible` | One of several candidates, a callback given to a library, or a match by method name alone |

They are about what the line calls *if it runs*; the tool does not work out
whether a line ever runs. Use `-min likely` to leave out the guesses.

`when` lists the conditions and loops around a call, outermost first, such as
`if user.isAdmin`, `else x > 1`, `loop` or `on error`. Calls are in the order of
the code. An earlier `return` and `a && f()` are not in `when`.

### Requests and routes

`request` is the address a call asks for, such as `GET /users/*`. When exactly one
route in the project has that method and address, the call is linked to the
functions that answer it, with the reason `address`. An address is read through
fields and constants of the same file (`this.host + '/login'`). A wrapper such as
`asyncHandler(save)` stands for `save`.

| Language | Routes | Requests |
|---|---|---|
| JavaScript/TypeScript | Express and similar, Nest | `http.get`, `axios`, `fetch`; Angular templates and pages |
| Python | Flask, FastAPI, Django (`path`) | `requests`, `httpx` |
| Go | `net/http`, Gin, Chi and similar | `http.Get` |
| Java | Spring | |

The patterns are in the `web` and `when` sections of each `language.yaml`.

`incomplete: true` marks a call with so many candidates that some were dropped.

The same files, rules, language files and program version give the same bytes,
on any number of processor cores.

## Corrections: `calltrail/rules.yaml`

Put this file in the scanned project. Corrections are applied while the graph is
built, so whatever follows from a corrected call is corrected too.

```yaml
version: 1

ignore:                       # do not read these files
  - "generated/**"

rules:
  - id: no-test-double        # false positive: this link is wrong
    why: FakeMailer is only used in tests
    remove: { from: "src/**", to: "**#FakeMailer.*" }

  - id: plugin-entry          # false negative: this link is missing
    add: { from: "src/plugins.py#load", to: "src/csv.py#register" }

  - id: handler               # this call reaches exactly these
    set: { from: "src/app.py#dispatch", call: "handlers[name]", to: ["src/app.py#on_save"] }

  - id: db-type               # this variable holds this class
    type: { in: "src/app.py#main", name: db, is: "src/db.py#Postgres" }

  - id: factory               # this function returns this class
    returns: { of: "src/db.py#connect", is: "src/db.py#Postgres" }
```

- `from`, `to` (in `remove`), `in`, `of` and `call` may use `*`, which stops at `/`
  and `#`, and `**`, which does not. `call` is the call's `text` in the graph.
  `line` narrows `remove`, `set` or `add` to one line.
- `type` and `returns` replace what was found; they do not add to it.
- `external:stripe.charge` names a function outside the project.
- Two rules that contradict each other are an error, as is a misspelt key.
- A rule that names a function that no longer exists is not used, and is
  reported together with functions of the same name elsewhere. `-strict` makes unused rules an error, which
  is useful in CI.

Prefer `type` and `returns`: one of them often corrects many calls.

## Benchmarks

| Compared with | Found | Correct |
|---|---|---|
| Go's own `callgraph -algo vta`, on golang.org/x/tools v0.54.0 (4,331 links inside the project) | 96.9% | 90.5%; `certain` and `likely`: 99.8% |
| PyCG's micro-benchmark: 696 small Python programs with hand-written answers | 80.6% | 84.5% |

The Python programs each test an unusual feature, and count a call in code that
never runs as wrong. The errors of both sets were read while the tool was being
improved, so expect somewhat less on other code. JavaScript, Java and C/C++ have
tests but were not measured against a reference.

## Limits

- No static tool finds every call. Names built at run time, `eval`, reflection,
  dependency injection and descriptors are missed; add a rule.
- C and C++ are read without running the preprocessor, so a macro that makes
  code from pieces can hide calls. Files affected are listed in `problems`. All
  branches of `#ifdef` are included.
- C++ templates and `using namespace` are approximated.
- Libraries are not analysed. A callback given to one is assumed to be called.
- `.gitignore` is not read. Hidden folders, links, dependency folders such as
  `node_modules`, and files over 4 MB are skipped.
- In very large projects fewer values per variable are followed; `problems` says so.

## Build

```sh
go test ./...
./build.sh      # dist/ for macOS, Linux and Windows, on Intel and ARM
```

`dist/browser/` runs in a web page, in a worker: `calltrail.js` explains how. It gives
the same graph as the program.

The first scan with a language compiles its parser and keeps the result in your
user cache folder (`calltrail`), which can be deleted at any time.

Adding a language needs no rebuild: see [LANGUAGES.md](LANGUAGES.md).

## Licence

Copyright 2026 Ashutosh K. Calltrail is available under the
[Apache License 2.0](LICENSE). The software it includes keeps its own licences,
listed in [THIRD-PARTY.txt](THIRD-PARTY.txt).
