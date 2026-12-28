#!/bin/bash
# Memory and load every 30 s until the job ends. usage: sample.sh <file>
while sleep 30; do
  date -u +%FT%TZ
  free -m
  docker stats --no-stream --format '{{.Name}} cpu={{.CPUPerc}} mem={{.MemUsage}}'
done >> "$1" 2>&1
