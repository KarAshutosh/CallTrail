# Adding a language

A language is one file, `<name>.calltrail`, in the `languages` folder next to the
program. The same file works on every system. It is a zip of:

- one or more tree-sitter parsers compiled to WebAssembly (`*.wasm`)
- `language.yaml`, which says what each kind of syntax means

The parser runs in a sandbox without access to files or the network. Even so,
language files are never loaded from the project being scanned.

## Steps

1. Add the grammar to `tools/parser/build.sh` and run it. This is the only step
   that needs a C compiler ([Zig](https://ziglang.org) 0.17).
2. Write `packs/<name>/language.yaml`. Start from the closest existing one.
3. Try it without packing: `calltrail scan project -languages packs`
4. `calltrail pack packs/<name> <name>.calltrail`, and put the file in `languages`.

A kind, field or token that the parser does not have is reported by name, so a
typing mistake does not go unnoticed.

## language.yaml

| Section | Says |
|---|---|
| `parsers` | Which parser reads which file extensions |
| `skip_dirs`, `skip_files_ending` | Dependencies and build output |
| `repairs` | Regular expressions for text the parser cannot read, blanked out if that leaves fewer errors |
| `modules` | How files refer to each other. `resolve` is `relative`, `dotted`, `package`, `go` or `include` |
| `meaning` | Facts about the language, such as the constructor's name |
| `library` | Library methods that call, store or return their arguments |
| `implicit` | Methods called by syntax, such as `+` or `with` |
| `when` | Syntax that decides whether code runs: `word`, and the fields `test`, `else` and `body` |
| `web` | Patterns for routes, requests, decorators with addresses, and templates |
| `nodes` | The role of each syntax node |

Each entry in `nodes` has a role, `do`, and says where its parts are:

```yaml
call: { do: call, function: function, args: arguments }
class_definition: { do: class, name: name, bases: superclasses/*, body: body }
```

A part is found with a path of steps separated by `/`; alternatives are
separated by `|`:

| Step | Finds |
|---|---|
| `name` | the child in the field `name` |
| `:identifier` | children of this kind |
| `'static'` | this token |
| `*` | all named children |
| `.` | the node itself |

A node without an entry has no meaning of its own; its children are still read.

Roles: `function` `param` `typeparam` `class` `namespace` `package` `var` `assign`
`declarator` `alias` `name` `member` `index` `this` `super` `call` `new` `element`
`construct` `methodref` `return` `yield` `await` `each` `comprehension` `list`
`object` `pair` `keyword` `spread` `value` `literal` `generic` `container` `import`
`export` `global` `scope` `decorated` `macro` `skip`.

All settings are described where they are defined, in `internal/pack/pack.go`.
A language whose files refer to each other in a new way needs a new `resolve`
strategy in `internal/engine/project.go`, and so a new build of the program.
