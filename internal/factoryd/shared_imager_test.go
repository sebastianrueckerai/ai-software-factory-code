package factoryd

// imagerForgejo is a scripted Forgejo for the imager: each project
// repository's factory/images.yaml on main, the dispatches of the code
// repository's project-image.yml, and sf/ai-software-factory-infra with
// its commits, main, the bot's fork and the pull requests. The bot reads
// every repository, owns its fork and merges; factory-config's token reads
// the infra repository; factory-ci's dispatches workflows only.

// imageBook is the imager's store: image_builds and the alerts, one per
// kind and fingerprint as the alerts table's unique index keeps them.

// load makes main's tree the version in force, as the loader does.

// file is path at the head of the fork's branch, or main's for "main".

// newImagerRig is sf/ai-software-factory-infra with main's factory/ the
// policy fixture, edited by edit, in force, demo-app/demo-app's
// factory/images.yaml images (none for ""), a registry holding the
// images key's signature of every digest main pins and the imager as
// factoryd wires it.

// build publishes the image of tag into repository as publish does, and
// answers its digest and the versions the store lists for it: the tag, the
// manifest its index names, and, signed, cosign's tag and signature
// manifest.

// imageSignals records the imager's signals as "<task> <signal> <image>:
// <refusal>", and a reopen as "reopen <task> <signal>".
