# Write operations of the Grafana, PagerDuty and Catchpoint connectors

These three connectors can read and write. The tools below change something outside Akmatori, and they are **off until you turn them on**:

| Connector | Setting | Tools |
|---|---|---|
| Grafana | `grafana_allow_writes` | `silence_alert`, `create_annotation` |
| PagerDuty | `pagerduty_allow_writes` | `acknowledge_incident`, `resolve_incident`, `reassign_incident`, `add_incident_note`, `send_event` |
| Catchpoint | `catchpoint_allow_writes` | `acknowledge_alerts` (also assigns and drops alerts), `run_instant_test` |

While the switch is off, Akmatori sends nothing for these tools. The agent gets an error that names the setting, and is told to put the action into its report instead. Reading is not affected.

## Turn it on or off

Open the connector on the **Connectors** page, tick **Allow write operations** and save. The change applies to the next call, also in an investigation that is already running.

The switch belongs to one connector. With two Grafana connectors you can allow writes in one and not in the other.

**There is no approval step.** While the switch is on, the agent can call these tools without asking you first. The rights of the API token still apply, so give the token only what the agent needs. The exception is `send_event` in PagerDuty: it uses the routing key that the agent passes, not the token of the connector.

## After an upgrade

Older versions had no such switch, and the agent could use these tools whenever the token allowed it. After the upgrade the switch is off in every connector, also in the ones you already have. Your settings and tokens stay as they are.

- **The agent only investigates:** you don't have to do anything.
- **A skill, runbook or cron job uses one of the tools above,** for example to silence alerts, acknowledge incidents or add notes: turn on **Allow write operations** in that connector. Until then these calls are refused.

At every start, the API writes one warning to its log with the names of the enabled connectors where the switch is off. If that is what you want, ignore it:

```bash
docker compose logs akmatori-api | grep "write operations are off"
```

## What the switch does not cover

- **External MCP servers** (custom connectors) can do whatever they offer. Sign in with a read-only token, or turn off single tools of the server in its connector.
- **SQL queries through Grafana.** `query_data_source` passes the query on to the data source. If the database user of that data source may write, an SQL query can write. Use a read-only database user in Grafana.

Other connectors have their own settings, for example allowed SSH commands or "Allow write operations" in Jira. This switch does not change them.
