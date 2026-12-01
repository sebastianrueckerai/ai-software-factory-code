(source_file
  (function_declaration
    name: (identifier) @name
    body: (block)? @body) @def.func)

(source_file
  (method_declaration
    receiver: (parameter_list
      (parameter_declaration
        type: [
          (type_identifier) @qualifier
          (pointer_type (type_identifier) @qualifier)
          (generic_type type: (type_identifier) @qualifier)
          (pointer_type (generic_type type: (type_identifier) @qualifier))
        ]))
    name: (field_identifier) @name
    body: (block)? @body) @def.method)

(source_file
  (type_declaration
    [
      (type_spec
        name: (type_identifier) @name
        type: [
          (struct_type (field_declaration_list) @body)
          (interface_type "{" @body)
          (_)
        ])
      (type_alias name: (type_identifier) @name)
    ] @def.type))

(source_file
  (const_declaration
    (const_spec name: (identifier) @name)) @def.const)

(source_file
  (var_declaration
    [
      (var_spec name: (identifier) @name)
      (var_spec_list (var_spec name: (identifier) @name))
    ]) @def.var)

(call_expression function: (identifier) @ref.call)

(call_expression
  function: (selector_expression
    operand: (_) @qualifier
    field: (field_identifier) @ref.call))

(type_identifier) @ref.type

(qualified_type
  package: (package_identifier) @qualifier
  name: (type_identifier) @ref.type)

(import_spec path: (interpreted_string_literal) @import)

(comment) @comment

; @guard is the one statement of an if's block, the if having no else.
(if_statement
  !alternative
  consequence: (block
    (statement_list
      .
      [(return_statement) (continue_statement) (break_statement)] @guard
      .)))
