# Wisping

A latency and packet-loss monitor: one binary that probes your targets,
stores every result, and draws the spread of latency over time.

## Origins

Wisping is inspired by [SmokePing](https://github.com/oetiker/SmokePing) by
Tobias Oetiker and Niko Tyni. It borrows SmokePing's central ideas: probing in
rounds, the smoke graph, and showing loss by colour. See [CREDITS.md](CREDITS.md).

Wisping is an independent project. It is not affiliated with or endorsed by
SmokePing or its authors, shares no code with it, and does not read
SmokePing's configuration or data files.

## Status

Early development. Nothing here is usable yet.

## Building

    make build     # produces bin/wisping
    make test
    make lint

## Licence

GPL-2.0-or-later, the same terms as SmokePing. See [LICENSE](LICENSE) and
[COPYRIGHT](COPYRIGHT).
