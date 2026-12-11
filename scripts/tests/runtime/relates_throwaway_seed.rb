# Run inside the disposable OpenProject database after the standard seeder.
require "json"

def result!(call)
  raise call.errors.full_messages.join(", ") unless call.success?

  call.result
end

version = OpenProject::VERSION.to_semver
raise "expected OpenProject 17.6.x, got #{version}" unless version.start_with?("17.6.")

admin = User.admin.active.where.not(type: "SystemUser").first or raise "no seeded admin"
User.current = admin
project = result!(Projects::CreateService.new(user: admin).call(
  name: "Disposable date relations",
  identifier: "disposable-date-relations",
  public: false,
  workspace_type: "project",
  enabled_module_names: %w[work_package_tracking]
))
type = project.types.find_by(is_milestone: false) or raise "no enabled non-milestone type"
creator = WorkPackages::CreateService.new(user: admin)

pairs = %w[relates follows relates_manual].to_h do |kind|
  source = result!(creator.call(
    project:, type:, subject: "#{kind} source", schedule_manually: true,
    start_date: Date.new(2030, 1, 7), due_date: Date.new(2030, 1, 8),
    send_notifications: false
  ))
  target = result!(creator.call(
    project:, type:, subject: "#{kind} target", schedule_manually: true,
    start_date: Date.new(2030, 1, 9), due_date: Date.new(2030, 1, 10),
    send_notifications: false
  ))
  [kind, { source: source.id, target: target.id }]
end

anchor = result!(creator.call(
  project:, type:, subject: "Fixed predecessor", schedule_manually: true,
  start_date: Date.new(2030, 1, 7), due_date: Date.new(2030, 1, 8),
  send_notifications: false
))

token = Token::API.create!(user: admin, data: { name: "disposable-date-relations" })
puts "SEED_JSON=" + JSON.generate(version:, pairs:, anchor: anchor.id, token: token.plain_value)
