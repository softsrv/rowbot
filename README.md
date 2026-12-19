# RowBot

A Discord bot that posts your Concept2 Logbook results (rowing, skiing, biking, and more) to your Discord server as a generated result card, whenever you finish a workout. Built with Go, HTMX, and Tailwind/DaisyUI.

## Deploys

Successful CI runs for pushes to `main` automatically trigger the [Release workflow](.github/workflows/release.yml). If the commit is still the tip of `main` when Release starts, it publishes `rowbot:<sha>` and `rowbot:latest`, then deploys the SHA-tagged image to Cloud Run. No Git tag or manual step is required.

Cloud Run pulls that image through the Artifact Registry remote repository `dockerhub` (`us-central1-docker.pkg.dev/softsrv-206519/dockerhub/<docker-user>/rowbot:<sha>`), which proxies Docker Hub. A plain `docker.io` reference would resolve through `mirror.gcr.io`, which doesn't have a just-pushed tag and fails the deploy with "image not found". The repository is shared with chorus and was created once by hand (Docker format, remote mode, source Docker Hub, region `us-central1`).

## TODO

- See if more info can be added to the Discord bot automatically, like release version
- `/setchannel` silently replaces a guild's previously configured reporting channel (one channel per guild, enforced by a unique constraint) with no warning to the user that this is happening — document the behavior and/or have the command warn when it's overwriting an existing channel rather than setting one for the first time. or allow a user to configure multiple channels
