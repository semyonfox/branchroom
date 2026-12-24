# Questions

Questions keep "how do I" separate from work that needs doing. A repository admin turns them on in **Settings → Enable questions**. They are off by default.

A **Questions** tab then appears next to Issues. Anyone who can open an issue can choose **Ask a question** there. Questions do not show or count in the issue list. The number on the tab is how many are open without an answer.

The person who asked, or anyone who can write issues, can choose **Mark as answer** on a comment. The answer then shows under the question with a link to the comment. Only one comment can be the answer. Deleting that comment removes the mark. Marking an answer does not close the question.

Search on the Questions tab covers questions and their comments, answered or not.

A question that turns out to be work can become an issue. Open the menu beside the title and choose **Make this an issue**. **Turn into a question** does the reverse. The number, link, comments, labels and marked answer all stay.

A question is an issue with its own list, so notifications, permissions, labels and assignees work the same way. Milestones and projects still count the questions you add to them.

## API

`GET /repos/{owner}/{repo}/issues?type=questions` lists questions. `type=issues` leaves them out, and no type returns everything. A question carries a `question` object with `answer_comment_id`.

Send `is_question` when creating or editing an issue to ask or convert, and `answer_comment_id` when editing to mark the answer. 0 removes the mark.
