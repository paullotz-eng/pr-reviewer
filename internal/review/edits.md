

## Changes

`edits` are exact replacements: `old` must occur exactly once in the file, copied character by character from what you read, with enough lines around it to be unique; `new` replaces it. To create a file, leave `old` empty and give the whole content in `new`. Edits to the same file are applied in the order you give them. Change only what is needed, in the style of the code around it. Leave the list empty if the code should stay as it is.

`message` is the commit message for all changes together: one line, conventional commits style, like "fix: return 404 for deleted users".
