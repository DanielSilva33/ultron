# Testing lessons

Lessons every agent on the demo projects follows.

## Run the real Postgres suite for SQL changes

The in-memory fakes reproduce production bugs faithfully, so a green fake suite proves nothing about SQL. Every query change gets a case in the database suite, against a real Postgres.

## Break every new test once

Write the test, commit it green, then break the code it guards on purpose and watch it go red. A test that stays green under the break guards nothing. Restore the file with git checkout afterwards.

## Retry a flaky end-to-end test once

Parallel gates share one database server. Retry a red end-to-end test a single time; a second red is a real failure.
