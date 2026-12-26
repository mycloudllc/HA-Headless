#!/bin/bash
# watch.sh <script> <pattern> <seconds>: start a VM and wait for a line on its console
cd "$(dirname "$0")/.."; L=build/vm/serial.log; rm -f $L; setsid nohup bash "$1" > build/vm.out 2>&1 &
cd "$(dirname "$0")/.."; for i in $(seq $(($3/3))); do sleep 3; grep -qaE "$2" build/vm/serial.log 2>/dev/null && break; done; sleep 8
