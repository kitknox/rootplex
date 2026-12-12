# Executable block plugins

An operator can add block creators by pointing `server run --block-dir DIR`
at one or more trusted directories. Every non-hidden regular executable
there runs as the server user. The server skips symbolic links. Use a
dedicated directory. Clients can invoke any method you export.

## A minimal creator

Save the following executable as `$HOME/.config/rootplex/blocks/example`.
Run `chmod 700` on the file.

```sh
#!/bin/sh
case "$1" in
  --describe)
    cat <<'JSON'
{
  "name": "example.tools",
  "title": "Tools",
  "flavors": [
    {"name": "demo", "title": "Demo", "options_schema": {"type": "object"}}
  ],
  "api": {
    "methods": {
      "ping": {
        "description": "Check that the plugin can respond.",
        "input_schema": {"type": "object"},
        "output_schema": {"type": "object", "required": ["ok"]}
      }
    }
  }
}
JSON
    ;;
  --call)
    read -r request
    echo '{"result":{"ok":true}}'
    ;;
esac
```

```sh
rootplex server run --block-dir "$HOME/.config/rootplex/blocks" --block-plugin-reload
```

Use another terminal to create a session and a detached block, then invoke
its method.

```sh
rootplex new tools
rootplex block new example.tools.demo -s tools --label demo
rootplex block call ping -s tools -b demo
```

## JSON interface

Discovery runs the executable with `--describe`. Its standard output must
be one creator object with a qualified name, at least one flavor and a map
of method definitions. Names use ASCII letters, digits, hyphens and
underscores. Each dot-separated part starts with a letter. The server
includes these definitions in discovery and supports both qualified calls
and `block.method`.

Each invocation starts a new process with `--call` and one line of JSON
on stdin. The object contains `client_id`, `session_id`, `block_id`,
`flavor`, `method`, `options`, `args` and `state`. The method is the short
name. The initial state is null. Write a single JSON object on stdout.

- `result` is the object returned to the client.
- `state` replaces the block's saved state with an object or null. Omit it to leave state unchanged.
- `events` is an optional list of objects with `name` and `payload`. Declare each payload schema in the creator's `api.events` map.
- `error` is a nonempty message that fails the call without committing state.

State commits after a successful response. A second call on a busy block
returns a conflict. Each process has five seconds and a one MiB stdout
limit. Use short-lived operations. This interface has no continuous byte
stream, persistent child process or asynchronous event source.

The server reads executable changes on the next invocation.
`--block-plugin-reload` additionally checks file sizes and modification times
once per second and refreshes discovery. Invalid refreshes leave the previous
catalog in place. Close existing blocks before removing their flavors.
