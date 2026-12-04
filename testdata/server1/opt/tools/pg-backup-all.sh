#!/bin/bash
pg_dumpall -U postgres > /srv/backups/all-$(date +%F).sql
