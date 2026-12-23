# Security

One person maintains Ultron, in their free time. There is no promise about how fast an answer comes, and no reward.

**Report a problem in private**, not in an issue: on the repository's page on GitHub, open Security, then "Report a vulnerability". Say what you did, what happened and which commit you run (`ultron version`). Leave out your own tokens and your own data.

**In scope**, on the newest `main`:

- a way to read or change what Ultron keeps from another machine, from a web page, or without a token;
- a token that can do more than its class allows;
- a secret or a text that is stored or sent although the documentation says it is not;
- a way out of the fence that [What the fence does not stop](docs/guards.md#what-the-fence-does-not-stop) does not name.

**Out of scope**, because the documentation says so already: a program that runs as you can read your token files, and the filter for secrets works by pattern and can miss one.
