# ADR-0003 Keep merge queue groups at a fixed size and stop them when many changes break

We replayed 567 entries of a public merge queue and tried group sizes that adapt
to the failure rate, a risk score per pull request, and ways to search a failed
group. Settings were chosen on the first 80% and scored on the last 20%, then on
two other projects that nobody had tuned on.

- A risk score was no better than a constant. The history held six real breaks.
- Adaptive sizes matched a fixed size while few changes broke, and lost to one
  run each once about one in ten did. A fixed size that switches off is simpler
  and does as well.
- Running failed jobs once more cut wrongly removed changes from 4 to 8% to
  under 1%, and saved compute, because a removed change is tested again later.
- Searching a failed group with several runs at once shortens the wait and costs
  about the same, because one round replaces three.

The switch counts the last 50 outcomes of the branch and starts from a mild
assumption of 2% failures over 20 entries, so one early failure changes nothing.
The scores on the two other projects are from the same rule with 10 entries.

On the project where a tenth of the changes break, the rule saved 6 to 9% of the
runner minutes with nearly the same wait at the normal pace. Fixed groups saved
more, and at twenty times the pace made the slowest landings wait seven times
longer. Groups stay off by default.

Look at this again when a queue here has a few hundred outcomes of its own.
