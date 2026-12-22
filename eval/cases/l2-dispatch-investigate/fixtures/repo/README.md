# Nightly report job

Run `scripts/nightly_report.sh` to build the daily totals from `data/orders.csv`.
The job has been exiting non-zero in production; a failed run log is kept in
`logs/nightly-report.log`.
