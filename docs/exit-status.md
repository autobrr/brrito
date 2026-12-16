# Exit status

Scripts can distinguish input errors that need fixing from machine failures:

| Status | Meaning |
|---|---|
| `0` | Done. |
| `1` | Failed on the machine, or brrito could not finish (for example, another brrito process holds the lock). A retry may succeed. |
| `2` | Input rejected: an invalid command, flag, argument, `brrito.toml`, or a value the recipe or machine does not accept (such as an unknown version, a port in use, or a nonexistent owner). brrito changes nothing when it exits `2`. |

## Command-specific rules

- **`brrito apply`**: exits `2` if every failing app was rejected for what the file requested, and `1` if any app failed on the machine. Apps that succeeded stay applied in either case.
- **`brrito repair` and `brrito status`**: read what they need from saved state, so they exit `1` when the machine changed underneath an app (for example, an owner's home directory moved).
