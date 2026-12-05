# Changelog

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added

### Changed

### Deprecated

### Removed

### Fixed

### Security

## [1.1.0] - 2026-12-05

### Added

- The comment posted when the rules fail now links the pre-defined rules to the block that defines them, pinned to the commit that ran.
  ([#58](https://github.com/sonolink/arbiterer/pull/58))
- The comment now has `Recheck`, `Unlink`, and `Delete my data` links. Each asks the author to sign in with GitHub first, and `Unlink` and `Delete my data` ask them to confirm.
  ([#73](https://github.com/sonolink/arbiterer/pull/73))
- The `max-link-age` input, which makes a link expire after a set number of hours / days, so contributors must link again.
  ([#84](https://github.com/sonolink/arbiterer/pull/84))

### Changed

- The comment now says when a recheck is running, and asks the author to link again after they unlink or delete their data.
  ([#73](https://github.com/sonolink/arbiterer/pull/73))

### Removed

- The `/arbiterer recheck` command. Use the `Recheck` link in the comment instead.
  ([#73](https://github.com/sonolink/arbiterer/pull/73))

## [1.0.1] - 2026-11-27

### Changed

- Migrated to the new domain, `arbiterer.sonolink.dev`.
  ([#62](https://github.com/sonolink/arbiterer/pull/62))

## [1.0.0] - 2026-10-21

### Added

- Initial release.

[Unreleased]: https://github.com/sonolink/arbiterer/compare/v1.1.0...HEAD
[1.1.0]: https://github.com/sonolink/arbiterer/releases/tag/v1.1.0
[1.0.1]: https://github.com/sonolink/arbiterer/releases/tag/v1.0.1
[1.0.0]: https://github.com/sonolink/arbiterer/releases/tag/v1.0.0
