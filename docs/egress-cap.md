# Monthly egress cap (EXC-844)

Runs only with `FEATURE_FREELIMITS` and `FEATURE_NETMETER` on. Both are off in prod.

When the bytes a project's apps sent in a calendar month (UTC), as measured by the network meter, reach the plan's allowance:

1. The project is recorded in `egress_caps` for that month.
2. Its running apps are throttled in place by the free-limits sweeper, to the plan's over-cap rate. A throttle never raises a rate that is already lower. No deploy is made.
3. The owner gets one email (retried until it is sent).
4. The admin review list gets one `monthly_egress_cap` row per owner, refreshed on every look. Dismissing it mutes it like any other review.
5. On the first look of the next month the throttle is lifted.

Deleted apps count toward the project's month. Nothing is stopped or deleted. Enterprise has no cap; an unknown plan gets the Free cap.

| Variable | Default | Meaning |
|---|---|---|
| `FREELIMITS_FREE_MONTHLY_EGRESS_BYTES` | 20000000000 | Free allowance per month; 0 turns the cap off |
| `FREELIMITS_FREE_OVER_CAP_EGRESS_BPS` | 64000 | rate once over, bits per second |
| `FREELIMITS_STANDARD_MONTHLY_EGRESS_BYTES` | 0 | Standard allowance; 0 is no cap |
| `FREELIMITS_STANDARD_OVER_CAP_EGRESS_BPS` | 0 | Standard over-cap rate |
| `FREELIMITS_CAP_CHECK_SECONDS` | 300 | how often the leader adds up the month |

A bad value stops the boot. The sweeper on another replica sees the cap state within its ten-minute look.
