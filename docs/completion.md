# tw completion

Print a shell completion script for bash, zsh or fish. The `.deb` package
installs completions for both `tw` and `toolwright`; use this when you
installed from source or with `go install`.

```
tw completion bash|zsh|fish
```

```bash
# bash
tw completion bash | sudo tee /etc/bash_completion.d/tw >/dev/null
# zsh (any directory in $fpath)
tw completion zsh > "${fpath[1]}/_tw"
# fish
tw completion fish > ~/.config/fish/completions/tw.fish
```

An unknown shell is a usage error (exit 2).
