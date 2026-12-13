# Contributing

Start from the current development branch and keep each change focused on one behavior. Read the [architecture guide](docs/architecture.md) to locate the owner of that behavior and the [development guide](docs/development.md) for the test commands.

- Preserve stable source identity, task deduplication, and per-destination receipts.
- Use local fixtures for authentication, account selection, and delivery tests. Add a regression test when you change retry or cleanup behavior.
- Keep credentials, application state, private media, production records, and deployment backups outside the change.
- Include the test and rollback impact in the pull request. Check the diff before committing.

Project-specific instructions live in [AGENTS.md](AGENTS.md). Report security issues via the private channel described in [SECURITY.md](SECURITY.md).
