package cmd

import (
	"fmt"
	"net/http"
	"net/url"
	"text/tabwriter"

	"github.com/urfave/cli/v2"
)

// vcsstarBinding mirrors handlers.VCSStarBindingResponse.
type vcsstarBinding struct {
	ProjectID            string `json:"project_id" yaml:"project_id"`
	Instance             string `json:"instance" yaml:"instance"`
	Repository           string `json:"repository" yaml:"repository"`
	Active               bool   `json:"active" yaml:"active"`
	Checkout             string `json:"checkout" yaml:"checkout"`
	ReevaluateOnBaseMove bool   `json:"reevaluate_on_base_move" yaml:"reevaluate_on_base_move"`
	WebhookURL           string `json:"webhook_url" yaml:"webhook_url"`
}

func renderVCSStarBinding(format string, b *vcsstarBinding) error {
	return render(format, b, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "project_id\t%s\n", b.ProjectID)
		fmt.Fprintf(w, "instance\t%s\n", b.Instance)
		fmt.Fprintf(w, "repository\t%s\n", b.Repository)
		fmt.Fprintf(w, "active\t%t\n", b.Active)
		fmt.Fprintf(w, "checkout\t%s\n", b.Checkout)
		fmt.Fprintf(w, "reevaluate_on_base_move\t%t\n", b.ReevaluateOnBaseMove)
		fmt.Fprintf(w, "webhook_url\t%s\n", b.WebhookURL)
	})
}

// projectsVCSStarCommand manages the VCSStar binding of a project
// (docs/vcsstar.md).
var projectsVCSStarCommand = &cli.Command{
	Name:  "vcsstar",
	Usage: "Bind a project to a repository of the configured VCSStar instance",
	Subcommands: []*cli.Command{
		{
			Name:      "get",
			Usage:     "Show the VCSStar binding of a project",
			ArgsUsage: "<project-id>",
			Flags:     append(apiFlags(), formatFlag()),
			Action: func(ctx *cli.Context) error {
				projectID, client, err := projectTarget(ctx)
				if err != nil {
					return err
				}
				var binding vcsstarBinding
				if err := client.doJSON(http.MethodGet, "/api/v1/projects/"+url.PathEscape(projectID)+"/vcsstar", nil, http.StatusOK, &binding); err != nil {
					return err
				}
				return renderVCSStarBinding(ctx.String("format"), &binding)
			},
		},
		{
			Name:      "set",
			Usage:     "Create or replace the VCSStar binding of a project",
			ArgsUsage: "<project-id>",
			Flags: append(append(apiFlags(), formatFlag()),
				&cli.StringFlag{Name: "repository", Usage: "org/name on the VCSStar instance", Required: true},
				&cli.BoolFlag{Name: "inactive", Usage: "Verify and record deliveries but start nothing; the mirror stays the event source"},
				&cli.StringFlag{Name: "checkout", Value: "vcsstar", Usage: `Clone source of jobs: "vcsstar" or "project" (the repository URL of the project)`},
				&cli.BoolFlag{Name: "no-base-move-reevaluation", Usage: "Do not evaluate open pull requests again when their base branch moves"},
			),
			Action: func(ctx *cli.Context) error {
				projectID, client, err := projectTarget(ctx)
				if err != nil {
					return err
				}
				active := !ctx.Bool("inactive")
				reevaluate := !ctx.Bool("no-base-move-reevaluation")
				body := map[string]interface{}{"repository": ctx.String("repository"), "active": active,
					"checkout": ctx.String("checkout"), "reevaluate_on_base_move": reevaluate}
				var binding vcsstarBinding
				if err := client.doJSON(http.MethodPut, "/api/v1/projects/"+url.PathEscape(projectID)+"/vcsstar", body, http.StatusOK, &binding); err != nil {
					return err
				}
				return renderVCSStarBinding(ctx.String("format"), &binding)
			},
		},
		{
			Name:      "delete",
			Usage:     "Remove the VCSStar binding of a project",
			ArgsUsage: "<project-id>",
			Flags:     apiFlags(),
			Action: func(ctx *cli.Context) error {
				projectID, client, err := projectTarget(ctx)
				if err != nil {
					return err
				}
				if err := client.doJSON(http.MethodDelete, "/api/v1/projects/"+url.PathEscape(projectID)+"/vcsstar", nil, http.StatusNoContent, nil); err != nil {
					return err
				}
				fmt.Printf("VCSStar binding removed: %s\n", projectID)
				return nil
			},
		},
	},
}

func init() {
	ProjectsCommand.Subcommands = append(ProjectsCommand.Subcommands, projectsVCSStarCommand)
}
