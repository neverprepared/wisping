# Credits

Wisping exists because of [SmokePing](https://github.com/oetiker/SmokePing),
written by its original authors **Tobias Oetiker** and **Niko Tyni**.

SmokePing's own contributor list also credits:

- Simon Leinen, for SNMP_Session
- David Schweikert, for Config::Grammar
- Jack Cummings, for proper graphs with pings longer than 10 seconds

and there are many more contributors recorded in SmokePing's
[CHANGES file](https://github.com/oetiker/SmokePing/blob/master/CHANGES) and
its [git history](https://github.com/oetiker/SmokePing/commits/master).

## What Wisping takes from SmokePing

Wisping is an independent implementation. No SmokePing code is copied except
as listed in this file. At present nothing is listed.

These ideas are adopted from SmokePing on purpose:

- measuring each target with a round of several probes, not one;
- the smoke graph: drawing the spread of latencies in each round as shaded
  bands around the median;
- colouring the median by packet loss, with thresholds at 0, 1, 5, 10, 25, 50
  and 100 percent;
- the default of 20 probes per round.
