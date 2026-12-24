# Fields and the table view

## Fields

Fields hold your team's own information on issues, such as an estimate, a customer or a review date. Open **Issues → Fields** to add one. Repository admins manage fields. Anyone who can write issues can set their values.

| Type | Value |
| --- | --- |
| Text | Up to 255 characters |
| Number | Any number, such as `2.5` |
| Date | `YYYY-MM-DD` |
| Single select | One option from a list you set |
| Checkbox | Ticked or not |

Each repository can have 50 fields. Names must be unique and cannot contain commas, colons or `|`. Removing an option clears it from the issues that use it. Deleting a field asks first and says how many issues lose a value.

Set values in the issue sidebar. Each change shows in the timeline. Fields belong to the repository and move with it when it is transferred. Organisation-wide fields are not available yet.

## Filter and sort

Choose **Fields** above the issue list to filter. You can also write filters in the address bar:

| Filter | Matches |
| --- | --- |
| `field.3=ready` | The value `ready` |
| `field.3=ready\|blocked` | Either value |
| `field.3=none` | Issues with no value |
| `field.4=1..5` | Numbers or dates in the range. Leave one side empty for an open range |
| `field.5=true` | Ticked checkboxes. `false` matches unticked ones |

The number is the field ID shown in the API. Each field adds two entries to the **Sort** menu. Issues without a value always come last. Single select fields sort by the option order.

## Table view

Choose **Table** above the issue list. Title, state, assignees, priority, labels, milestone and fields can all be edited in place. **Columns** chooses which columns show and in what order. **Save view** keeps the columns, order and filters together.

| Key | Action |
| --- | --- |
| Arrows, Home, End | Move between cells. Hold Ctrl with Home or End to go to the first or last row |
| Enter or F2 | Edit the cell, or toggle a checkbox |
| Enter, Esc | Save or cancel the edit |
| Space in the first column, or x | Select the row |
| Ctrl+Enter | Open the issue |

When rows are selected, editing one of them changes all of them. If someone else changed a cell since the page loaded, Cearta keeps their value, shows it and marks the cell. Check it and edit again. On a phone, each issue shows as a card.

## API and MCP

`GET /repos/{owner}/{repo}/issue_fields` lists fields with their IDs. `PATCH /repos/{owner}/{repo}/issues/{index}/fields` sets values:

```json
{"fields": [{"field": "Estimate", "value": "3", "expected": ""}]}
```

`field` takes the name or ID. `value` uses the formats above, with `true` for a ticked checkbox and an empty string to clear. `expected` is optional. When it is given and no longer matches, nothing changes and the response is `409`. Issues returned by the API include their values in `fields`.

The MCP `task` tool sets values with `custom_fields`, such as `{"Estimate": "3"}`, on `create` and `update`. The `fields` action lists the repository's fields.
