# Monthly egress cap (EXC-844)

Runs only with `FEATURE_FREELIMITS` and `FEATURE_NETMETER` on. Both are off in prod.

When the bytes an owner's apps sent in a calendar month (UTC), as measured by the network meter, reach the plan's allowance:

1. The owner is recorded in `egress_caps` for that month. The allowance belongs to the owner, so deleting and recreating a project gives no fresh one; deleted apps and projects count.
2. Every project of that owner, a project created later included, is held to the plan's over-cap rate by the free-limits sweeper, in place and without a deploy. A throttle never raises a rate that is already lower. A deploy or a new app renders at the same rate.
3. The owner gets one email. A failed send is retried after a wait that doubles from `FREELIMITS_CAP_MAIL_BACKOFF_SECONDS`, up to `FREELIMITS_CAP_MAIL_MAX_ATTEMPTS`; an owner with no address is not retried.
4. The admin review list gets one `monthly_egress_cap` row per owner, refreshed on every look. Dismissing it mutes it like any other review.
5. On the first look of the next month the throttle is lifted. Turning `FEATURE_NETMETER` off lifts it at once.

The mail is sent off the tick, one run at a time, so a slow mail server never delays a throttle. The cap runs on every tick of the limit sweeper's leader, so the replica that decides a throttle applies it on its next tick (about 10 seconds). There is no cross-replica delay.

If the cap state cannot be read, the last answer of the month stands, so a short database error does not roll pods. With no earlier answer, a deploy is held to the throttle (never to the plan rate) and the sweeper leaves running apps alone until the state can be read.

An owner is judged on the strictest allowance among its projects' plans. An unknown plan gets the Free cap, so it is never uncapped. Enterprise has no cap. Only traffic stamped with a plan that has a cap counts, so paid-org traffic of the same owner does not use up a Free allowance. Meter rows with no owner stamp (from before the stamp existed) cannot be attributed and do not count. The meter keeps hourly rows 32 days, so a 31-day month is counted whole.

| Variable | Default | Meaning |
|---|---|---|
| `FREELIMITS_FREE_MONTHLY_EGRESS_BYTES` | 20000000000 | Free allowance per month; 0 turns the cap off |
| `FREELIMITS_FREE_OVER_CAP_EGRESS_BPS` | 64000 | rate once over, bits per second |
| `FREELIMITS_STANDARD_MONTHLY_EGRESS_BYTES` | 0 | Standard allowance; 0 is no cap |
| `FREELIMITS_STANDARD_OVER_CAP_EGRESS_BPS` | 0 | Standard over-cap rate |
| `FREELIMITS_CAP_CHECK_SECONDS` | 300 | how often the leader adds up the month |
| `FREELIMITS_CAP_MAIL_MAX_ATTEMPTS` | 5 | mail tries per owner and month |
| `FREELIMITS_CAP_MAIL_BACKOFF_SECONDS` | 600 | wait after the first failed try, doubled each time |

A bad value stops the boot.
