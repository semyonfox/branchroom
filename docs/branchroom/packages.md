# Who can see a package

A package follows its owner: everyone who can see the user or organisation can see and download it.

A package linked to a private repository is closed. Only people who can read that repository, and people who can write the owner's packages, see it in lists or can download it. Jobs of the repository can download it with their token. Others get "not found".

- The package page and its settings say when a package is closed, or open although its repository is private.
- Use **Close to people who can't read the repository** or **Open to everyone who can see the owner** in the package settings to change it.
- Removing the link or deleting the private repository leaves the package closed until someone opens it. Linking it to a public repository opens it.
- Making a public repository private closes the packages linked to it.

Packages that were linked to a private repository before this rule existed stay open. Their pages say so, and you can close them in the settings.

## Debian, RPM, Alpine and Arch

These registries hand out one index with the names of all packages of an owner. Someone who may not see every package of the type can't fetch that index, so their package manager can't use the registry. Publish closed and open packages of these types under different owners.

The Git index for Cargo, `_cargo-index`, leaves out closed packages while the index repository is public. Cargo's default sparse index shows them to people with access.
