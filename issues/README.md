# Flint Issues

Start from the Flint project folder:

```sh
FLINT_PORT=8789 ./flint run issues
```

Open [Flint Issues](http://127.0.0.1:8789/). Enter a title, optionally add details, and save. Choose **Edit** next to an issue to update its title, details, or closed state. The list shows the updated issue under the same ID. If another user saved the issue while you were editing it, reload the issue before saving again. Choose **Open issues** to hide closed issues or **All issues** to show them again. **Search by title** matches literal text in either view. Leave it blank to clear the search. The search text and filter stay in the URL when you open an issue to edit.

The app declares the fields with `std.form[IssueDraft]` and describes one issue row in `collection_row`. `std.collection[Issue]` renders the list, looks up the issue to edit, and fills or clears the same form. The app handles validation, saving, and the messages people see.

Stop Flint with **Ctrl-C** and run the same command to see the saved issues again. Flint opens `issues/data/app.sqlite3` automatically. On the first SQLite startup it imports the old JSON records in one transaction and leaves those files in place as backups. Subsequent edits go to SQLite. Set `FLINT_DATA_DIR` to use a different directory.
