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

Early development. Wisping can probe ICMP targets on a schedule and store the
results, but there is no web interface yet, so there is nothing to look at.

## Running

    wisping check-config --config wisping.yaml
    wisping serve --config wisping.yaml --data ./data

A minimal `wisping.yaml`:

    targets:
      gateway:
        probe: icmp
        host: 192.168.1.1

`serve` does not need to run as root. On Linux it pings through an
unprivileged socket where the `net.ipv4.ping_group_range` setting allows, and
otherwise needs the `CAP_NET_RAW` capability, which the systemd unit below
grants. It rereads the config file when it changes, and on
`SIGHUP`; a file with a mistake in it is reported and the previous
configuration stays in use. `SIGTERM` or Ctrl-C writes what is pending and
exits.

On Linux, [packaging/systemd/wisping.service](packaging/systemd/wisping.service)
runs it as a service; installation steps are at the top of that file.

## Building

    make build     # produces bin/wisping
    make test
    make lint

## Licence

GPL-2.0-or-later, the same terms as SmokePing. See [LICENSE](LICENSE) and
[COPYRIGHT](COPYRIGHT).
