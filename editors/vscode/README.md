# Flint for VS Code

The extension recognizes `.fl` files, highlights Flint source, and provides a Flint diamond file icon for light and dark icon themes.

Install the `.vsix` using **Extensions: Install from VSIX…**, then open the Flint project. The language indicator for `feedback/browser.fl` and `feedback/server.fl` should say **Flint**.

The icon is a language default. If your file icon theme overrides it or has icons turned off, choose **Preferences: File Icon Theme** and select **Seti (Visual Studio Code)**.

To run the extension from source without installing it, open the project from a terminal:

```sh
code --extensionDevelopmentPath="$PWD/editors/vscode" "$PWD/feedback"
```
