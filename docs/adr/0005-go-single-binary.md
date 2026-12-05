# Runner, Hub and CLI are one Go binary with an embedded server-rendered UI

Everything ships as a single static Go binary with subcommands (config script, Sweep, Hub server, user management), using a pure-Go SQLite driver to avoid cgo cross-compilation. We chose it over Node.js and Python so a Raspberry Pi 4 install is one file with no runtime or package manager and a small memory footprint; the cost is a less rich UI, so the Hub starts server-rendered and a separate TypeScript frontend is deferred.
