# Vendored skills

`okf`, `validate` and `visualize` are the Open Knowledge Format skills from
[scaccogatto/okf-skills](https://github.com/scaccogatto/okf-skills) v0.6.0
(MIT, see each `LICENSE`; the OKF spec in `okf/reference/SPEC.md` is
Apache-2.0, see `okf/NOTICE`). They are copied unchanged so every maintainer
has them in Claude Code without installing the plugin. They maintain the
knowledge bundle in `/.okf/`.

The scripts run with `uv run` (Python 3.11+, PyYAML fetched by uv); they are
tooling only and not part of the Go module. To update, copy `skills/<name>/`
from a newer release over these folders and keep the `LICENSE` files.
