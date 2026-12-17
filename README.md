# RowBot

A Discord bot that posts your Concept2 Logbook results (rowing, skiing, biking, and more) to your Discord server as a generated result card, whenever you finish a workout. Built with Go, HTMX, and Tailwind/DaisyUI.

## Deploys

Successful CI runs for pushes to `main` automatically trigger the [Release workflow](.github/workflows/release.yml). If the commit is still the tip of `main` when Release starts, it publishes `rowbot:<sha>` and `rowbot:latest`, then deploys the SHA-tagged image to Cloud Run. No Git tag or manual step is required.

## TODO

- See if more info can be added to the Discord bot automatically, like release version
- `/setchannel` silently replaces a guild's previously configured reporting channel (one channel per guild, enforced by a unique constraint) with no warning to the user that this is happening — document the behavior and/or have the command warn when it's overwriting an existing channel rather than setting one for the first time. or allow a user to configure multiple channels
