# Contributing

Bug reports, ideas and pull requests are welcome. Reviews may take a while; this
is a side project. Report security problems [privately](SECURITY.md).

1. Branch from `develop` and open the pull request against `develop`. For larger
   changes, open an issue first.
2. Follow [development](../docs/development.md) for building and testing. If you
   touched templates or styles, commit the output of `make generate` and
   `make css`.
3. Add texts to both `en.json` and `de.json`.
4. Add a test for new behavior and update `docs/` if usage changes.
5. Use [Conventional Commits](https://www.conventionalcommits.org/), such as
   `fix(auth): refuse expired links`.

Use invented names and `example.com` addresses in tests and screenshots, never
real people, hosts or keys.
