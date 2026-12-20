# Feedback app

From the Flint project folder, run `./flint dev feedback` and [open the form in Chrome](http://127.0.0.1:8787/).

| File | What to look for |
| --- | --- |
| [browser.fl](browser.fl) | The form, the call to `submit`, and the saved list |
| [server.fl](server.fl) | Shared types and validation, server-side saving, and loading older entries |

The form is bound to `Submission`. `SubmissionLabels(...)` supplies one label per field, in record order. Flint chooses the controls and passes a typed `Submission` to `submit_form`.

The runtime keeps saved entries in the app's `data/` directory by default. Stopping the server does not delete them.

## Add a required field

Use a scratch copy so this exercise leaves your real feedback data alone. Run these commands from the project folder:

```sh
trial=$(mktemp -d /tmp/flint-feedback.XXXXXX)
cp feedback/server.fl feedback/browser.fl "$trial/"
FLINT_PORT=8788 ./flint dev "$trial"
```

Use the same terminal and keep the same `trial` value throughout. Open that scratch folder in your editor. Open [the scratch app](http://127.0.0.1:8788/), and save an entry named **Before**. Leave Flint running throughout the edit.

1. In the scratch `server.fl`, add `device: String` after `build: String` in `Submission`. Save the file. The preview points to the `Submission(...)` constructor in `server.fl` and shows its line and column because it still passes five arguments.
2. Fix the server. In `validate`, add `let device = trim(input.device)` alongside `name` and `build`. Before returning `valid(...)`, reject empty values with this guard:

   ```flint
   if device == "" {
     return invalid(FeedbackError("device", "Enter the device you tested."))
   }
   ```

   In `valid(Submission(...))`, insert `device` immediately after `build`. In `list_sessions`, add `"Not recorded"` in the third slot of `Submission("", "", 0, 0, false)`. That slot is the fallback for records saved before the field existed. Save the file. Flint now points to `SubmissionLabels` in `browser.fl` and report the missing sixth binding, including `device` in the expected list. The last working preview remains visible while you edit.
3. In the browser's `SubmissionLabels(...)`, insert `"Device tested (required)"` immediately after the build label. Flint creates the text input and passes its value to `submit_form(input: Submission)`. In `display_session`, append `+ optional_prefix(item.device)` to `label` so the new value appears in the saved list.
4. Save the browser file. The preview reloads automatically. Try saving with the device field blank. You should get **Enter the device you tested.** Fill it in and save an entry named **After**. Stop the server, run the command again, and reload. Both entries should be present. **Before** should show **Not recorded**, and **After** should show the device you entered.

![The finished walkthrough. The new Device field sits in the form, and the saved list shows a session with a device above an older one marked Not recorded.](../docs/feedback-preview.png)

The compiler catches missing labels and stale record constructors. Displaying the device in the saved list is still a separate choice. The browser check verifies that part.

## Troubleshooting

- **Port in use:** change `8788` in both the command and the browser URL. Keep using the same scratch directory.
- **Build tools missing:** a built macOS `bin/flint` runs without Node. Building from source requires Go and the macOS command line tools.
- **Need to see where a call runs:** use **Read the code** or **Server contract** in the app header. The contract shows the types, validation, and endpoint signatures available to the browser. Open `server.fl` locally to see the private bodies.
