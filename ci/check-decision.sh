#!/usr/bin/env bash
# PAR-53: a decision says what, why and what each option leads to. Runs the checks of its acceptance lines (needs a database: in a card run, start it as `testdb ci/check-decision.sh`).
set -euo pipefail
cd "$(dirname "$0")/.."
echo "A2: a result, question or decision without every part is refused";  go test ./pkg/broker/ -run 'NeedsTheWhole'
echo "A2: the duty is stated at exactly the steps that owe it";           go test ./pkg/graph/ -run OwnerGateAfter; go test ./pkg/render/ -run 'DecisionDuty|FakeHarnessFinds'
echo "A3, A4: picked options and own words reach the next run uncut";    go test ./pkg/engine/ -run 'Picked|OwnWords|FactoryQuestion'
echo "A1, A3, A4, A5, A6: the pages";                                     go test ./web/screens/work/ -run 'EveryPart|OldRequests|WhatWasChosen|RawHTML|NamesWhoActs'
go test ./pkg/richtext/
