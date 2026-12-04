# ADR-0001 Use the existing pull request actions in the inbox queue

The queue submits to the existing pull request endpoints. Those endpoints
already check permissions and run the same actions available on the pull
request page.

Merge, review and branch update redirect to the requested next page only
on success. The queue checks that redirect before advancing. An endpoint
marked with `data-expect="ok"` instead reports success with a 2xx response
without an error message. A successful action can still leave the pull
request in the view. In that case the server puts it at the back, just as
it does when the user skips it.
